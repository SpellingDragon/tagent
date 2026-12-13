package assembly

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/tool/subagent"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// TestRequestSnapshotsSingleSource pins the one home of the safe request snapshots: the capture fixes each request once and every read answers from it.
//   - the read face answers exactly the snapshots the capture holds, in fix order, each beside its decision
//   - the content read back is the captured snapshot's own content, byte for byte
//   - call arguments come from the same captured transcript; a call it never carried answers the empty object
//   - a second read answers the same snapshots, and a run beside no capture answers none
//
// 契约: docs/wiki/rl/rl-architecture.md#trajectory-capture
func TestRequestSnapshotsSingleSource(t *testing.T) {
	t.Run("the read face answers the capture's own snapshots", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		capture := snapshotTestCapture(t)
		run := snapshotTestRun(t, ctx, WithCapture(capture))
		turn := snapshotTestInvoke(t, ctx, run)
		if turn.DecisionCount != 2 {
			t.Fatalf("decisions = %d, want the tool call and the closing decision of one turn", turn.DecisionCount)
		}
		records := run.RequestSnapshots()
		refs := capture.SnapshotRefs()
		if len(records) != len(refs) {
			t.Fatalf("read face = %d snapshots, want the %d the capture holds", len(records), len(refs))
		}
		if len(records) != turn.DecisionCount {
			t.Fatalf("read face = %d snapshots, want one per decision beside the %d decisions", len(records), turn.DecisionCount)
		}
		fixed := capture.Snapshots()
		if len(fixed) != len(records) {
			t.Fatalf("capture account = %d snapshots, want the %d the read face answers", len(fixed), len(records))
		}
		for i := range records {
			if records[i].Decision != fixed[i].Decision {
				t.Fatalf("snapshot %d decision = %s, want the decision whose request it was fixed for %s",
					i, records[i].Decision, fixed[i].Decision)
			}
			if fixed[i].Decision != records[i].Decision {
				t.Fatalf("capture snapshot %d decision = %s, want the %s the read face answers",
					i, fixed[i].Decision, records[i].Decision)
			}
			held, err := capture.SnapshotOf(refs[i])
			if err != nil {
				t.Fatalf("read capture snapshot %d back: %v", i, err)
			}
			want, err := rl.MarshalSnapshot(held)
			if err != nil {
				t.Fatalf("marshal capture snapshot %d: %v", i, err)
			}
			got, err := rl.MarshalSnapshot(records[i].Snapshot)
			if err != nil {
				t.Fatalf("marshal read-back snapshot %d: %v", i, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("read-back snapshot %d = %s, want the capture's own content %s", i, got, want)
			}
		}
		if again := run.RequestSnapshots(); len(again) != len(records) {
			t.Fatalf("second read = %d snapshots, want the %d the first read answered", len(again), len(records))
		}
	})

	t.Run("call arguments are answered from the captured transcript", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		capture := snapshotTestCapture(t)
		run := snapshotTestRun(t, ctx, WithCapture(capture))
		snapshotTestInvoke(t, ctx, run)
		const issued = `{"path":"greet"}`
		if got := run.callArgumentsOf("call-1"); got != issued {
			t.Fatalf("call arguments = %q, want the %q the request was issued with", got, issued)
		}
		if got := run.callArgumentsOf("call-absent"); got != "{}" {
			t.Fatalf("arguments of a call no snapshot carried = %q, want the empty argument object", got)
		}
		carried := ""
		for _, one := range capture.Snapshots() {
			for _, message := range one.Snapshot.Messages {
				for _, call := range message.ToolCalls {
					if call.ID == "call-1" {
						carried = string(call.Function.Arguments)
					}
				}
			}
		}
		if carried != issued {
			t.Fatalf("captured transcript arguments = %q, want the %q the read answered", carried, issued)
		}
	})

	t.Run("a run beside no capture answers an empty read face", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		run := snapshotTestRun(t, ctx)
		snapshotTestInvoke(t, ctx, run)
		if records := run.RequestSnapshots(); len(records) != 0 {
			t.Fatalf("read face = %d snapshots beside no capture, want none fixed", len(records))
		}
		if got := run.callArgumentsOf("call-1"); got != "{}" {
			t.Fatalf("call arguments beside no capture = %q, want the empty argument object", got)
		}
	})
}

// TestProjectionRendersTheStatedMessageRole pins the one message-role rendering rule both assembly paths share.
//
// 契约: docs/wiki/memory/memory-architecture.md#event-shape
func TestProjectionRendersTheStatedMessageRole(t *testing.T) {
	projection := replay.NewReplayProjection()
	projection.Append(context.Background(), replay.WithMessageRole(replay.ProjectionEntry{
		Key:     "1-instruction",
		Type:    event.TypeExternalInput,
		Content: "review the change",
	}, string(model.RoleSystem)))
	projection.Append(context.Background(), replay.ProjectionEntry{
		Key:     "2-task",
		Type:    event.TypeExternalInput,
		Content: "the change under review",
	})
	messages, err := projectedSegment(context.Background(), nil, projection, FoldWindow{}, 2)
	if err != nil {
		t.Fatalf("project the entries: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("projected messages = %d, want the two entries", len(messages))
	}
	if messages[0].Role != model.RoleSystem {
		t.Fatalf("instruction role = %q, want the role its own message stated", messages[0].Role)
	}
	if messages[1].Role != model.RoleUser {
		t.Fatalf("task role = %q, want the frozen type's role beside a message stating none", messages[1].Role)
	}
}

// TestDelegatedAssemblyReadsItsInstructionThroughTheFileFact pins the preset read of a delegated assembly through the file change fact.
//
// 契约: docs/wiki/agent/event-flow.md#event-pipeline-atomic
func TestDelegatedAssemblyReadsItsInstructionThroughTheFileFact(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	const (
		bootBody = "PRESET-FACT-BOOT-INSTRUCTION"
		nextBody = "PRESET-FACT-NEXT-INSTRUCTION"
	)
	dir := t.TempDir()
	promptPath := filepath.Join(dir, "system.md")
	writePresetPrompt(t, promptPath, bootBody+"\n")

	spec := config.AgentSpec{
		ID:    "agent-a",
		Model: "model-a",
		Files: []config.FileRef{{Path: promptPath, Kind: config.FileKindPrompt}},
		Tools: []config.ToolRef{{Name: subagent.CallSubagentRef}},
	}
	decl := &config.Declaration{Entry: "agent-a", Agents: []config.AgentSpec{spec}}
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		"agent-a": {Model: &snapshotTestModel{answer: func(*model.Request) *model.Response {
			return &model.Response{
				Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "settled"}}},
				Done:    true,
			}
		}}},
	}, WithGovernance(snapshotTestGovernance{}))
	if err != nil {
		t.Fatalf("assemble the runtime: %v", err)
	}

	filed := presetFileFact(t, ctx, run, promptPath, bootBody+"\n")
	if filed.Type != event.TypeConfigChange {
		t.Fatalf("preset file fact type = %q, want the configuration change family", filed.Type)
	}
	if got := filed.Meta[event.MetaKeyConfigChangeDimension]; got != event.ConfigChangeDimensionFile {
		t.Fatalf("preset file fact dimension = %q, want the file dimension", got)
	}
	if filed.Owner.AgentID != "agent-a" {
		t.Fatalf("preset file fact owner = %q, want the agent whose prompt files carry the instruction", filed.Owner.AgentID)
	}

	assembly, err := run.presetAssembly(ctx, "agent-a", spec, nil)
	if err != nil {
		t.Fatalf("resolve the delegated assembly: %v", err)
	}
	if assembly.Instruction != bootBody {
		t.Fatalf("delegated instruction = %q, want the %q the file fact carries", assembly.Instruction, bootBody)
	}
	if after := run.CommittedFacts(); after != 1 {
		t.Fatalf("committed facts = %d after re-reading the same content, want the one fact the content names", after)
	}

	writePresetPrompt(t, promptPath, nextBody+"\n")
	assembly, err = run.presetAssembly(ctx, "agent-a", spec, nil)
	if err != nil {
		t.Fatalf("resolve the delegated assembly of the rewritten prompt: %v", err)
	}
	if assembly.Instruction != nextBody {
		t.Fatalf("delegated instruction beside the rewrite = %q, want the rewritten body %q", assembly.Instruction, nextBody)
	}
	if after := run.CommittedFacts(); after != 2 {
		t.Fatalf("committed facts = %d after the rewrite, want one fact per content version the assembly read", after)
	}
	rewritten := presetFileFact(t, ctx, run, promptPath, nextBody+"\n")
	if body := rewritten.Message.Content; !strings.Contains(body, nextBody) {
		t.Fatalf("rewritten preset file fact body = %q, want the rewritten body", body)
	}
	if earlier, err := run.CommittedEvent(ctx, presetFileFactID(promptPath, bootBody+"\n")); err != nil {
		t.Fatalf("read the earlier preset file fact back: %v", err)
	} else if earlier.Message.Content != filed.Message.Content {
		t.Fatalf("earlier preset file fact body = %q, want the content it filed, %q", earlier.Message.Content, filed.Message.Content)
	}
}

// writePresetPrompt writes one prompt body under the given path.
func writePresetPrompt(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create the prompt directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write the prompt file %s: %v", path, err)
	}
}

// presetFileFact reports the file change fact one preset read of the prompt files
// files: the identity is the one the boundary derives for the content, so a check
// reads the committed fact by it instead of scanning the chain.
func presetFileFact(t *testing.T, ctx context.Context, run *Run, path, content string) event.Event {
	t.Helper()
	fact, err := run.CommittedEvent(ctx, presetFileFactID(path, content))
	if err != nil {
		t.Fatalf("read the preset file fact of %s: %v", path, err)
	}
	return fact
}

// presetFileFactID derives the identity one preset read files for the content:
// the file reference the boundary reads the content under beside the content
// itself, exactly as the request boundary derives the file dimension identity.
func presetFileFactID(path, content string) event.EventID {
	ref := config.FileRef{Path: filepath.Base(filepath.FromSlash(path)), Kind: config.FileKindPrompt}
	return event.ConfigChangeFor("agent-a", event.ConfigChangeDimensionFile, fileFactGeneration,
		fileFactHeader(ref, content)+"\n"+content).ID
}

// snapshotTestCapture builds the trajectory capture one assembled run fixes its
// request views through: a real file writer under a temporary directory and one
// bounded sink over it, so the read holds what a production capture would.
func snapshotTestCapture(t *testing.T) *rl.TrajectoryCapture {
	t.Helper()
	writer, err := rl.NewFileCaptureWriter(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("open the capture writer: %v", err)
	}
	sink, err := rl.NewCaptureSink("run-request-views", rl.SinkConfig{}, writer)
	if err != nil {
		t.Fatalf("open the capture sink: %v", err)
	}
	capture, err := rl.NewTrajectoryCapture("run-request-views", sink, rl.SnapshotPolicy{})
	if err != nil {
		t.Fatalf("open the trajectory capture: %v", err)
	}
	return capture
}

// snapshotTestRun assembles the runtime over one scripted provider whose first
// decision calls a tool and whose second decision settles the turn, with the
// options the caller attaches: the extra option is how a test attaches the
// capture whose account the read face answers from, or leaves it beside none.
func snapshotTestRun(t *testing.T, ctx context.Context, opts ...Option) *Run {
	return snapshotTestRunWithTrim(t, ctx, true, opts...)
}

// snapshotTestRunWithTrim assembles the run and controls its post-seed trim.
func snapshotTestRunWithTrim(t *testing.T, ctx context.Context, trim bool, opts ...Option) *Run {
	t.Helper()
	round := 0
	var mu sync.Mutex
	provider := &snapshotTestModel{answer: func(*model.Request) *model.Response {
		mu.Lock()
		defer mu.Unlock()
		round++
		if round == 1 {
			return &model.Response{
				Choices: []model.Choice{{Message: model.Message{
					Role: model.RoleAssistant,
					ToolCalls: []model.ToolCall{{
						ID:   "call-1",
						Type: "function",
						Function: model.FunctionDefinitionParam{
							Name:      "echo-a",
							Arguments: []byte(`{"path":"greet"}`),
						},
					}},
				}}},
				Done: true,
			}
		}
		return &model.Response{
			Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "settled"}}},
			Done:    true,
		}
	}}
	decl := &config.Declaration{
		Entry:  "agent-a",
		Agents: []config.AgentSpec{{ID: "agent-a", Model: "model-a"}},
	}
	natives := map[event.AgentID]NativeAgent{
		"agent-a": {Model: provider, Tools: []trpctool.CallableTool{&snapshotTestTool{name: "echo-a", output: "out-a"}}},
	}
	options := append([]Option{WithGovernance(snapshotTestGovernance{})}, opts...)
	run, err := assemble(ctx, decl, natives, trim, options...)
	if err != nil {
		t.Fatalf("assemble the runtime: %v", err)
	}
	return run
}

// snapshotTestInvoke drives one invocation through the formal entry of the
// assembled run and returns the turn it served.
func snapshotTestInvoke(t *testing.T, ctx context.Context, run *Run) agent.Turn {
	t.Helper()
	turn, err := run.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-request-views",
		Episode:      "ep-request-views",
		Address:      event.Address{AgentID: "agent-a", SessionID: "session-request-views"},
		Input:        []model.Message{{Role: model.RoleUser, Content: "drive the tool"}},
	})
	if err != nil {
		t.Fatalf("invoke the assembled run: %v", err)
	}
	return turn
}

// snapshotTestModel is the scripted provider stand-in: it records the native
// request it was driven with and streams the scripted answer.
type snapshotTestModel struct {
	mu       sync.Mutex
	answer   func(*model.Request) *model.Response
	requests []model.Request
}

// GenerateContent records the native request and streams the scripted answer.
func (m *snapshotTestModel) GenerateContent(ctx context.Context, req *model.Request) (<-chan *model.Response, error) {
	m.mu.Lock()
	m.requests = append(m.requests, *req)
	answer := m.answer
	m.mu.Unlock()
	ch := make(chan *model.Response, 1)
	ch <- answer(req)
	close(ch)
	return ch, nil
}

// Info reports the scripted provider's descriptor.
func (m *snapshotTestModel) Info() model.Info {
	return model.Info{Name: "model-a"}
}

// snapshotTestTool is the native tool stand-in: it executes once per call and
// answers with its declared output.
type snapshotTestTool struct {
	name   string
	output string
}

// Declaration returns the declaration naming the stand-in tool.
func (t *snapshotTestTool) Declaration() *trpctool.Declaration {
	return &trpctool.Declaration{Name: t.name}
}

// Call executes the stand-in tool once and reports its declared output.
func (t *snapshotTestTool) Call(context.Context, []byte) (any, error) {
	return t.output, nil
}

// snapshotTestGovernance is the passing governance stand-in: the publication
// checks of this assembly answer pass at every required name, so the test reads
// the snapshot account rather than a governance ruling.
type snapshotTestGovernance struct{}

// Check answers every required check of one candidate plan with a pass.
func (snapshotTestGovernance) Check(context.Context, state.StatePlan) (map[state.CheckName]state.CheckAnswer, error) {
	return map[state.CheckName]state.CheckAnswer{
		"eval":       {Name: "eval", Verdict: state.CheckPass},
		"benchmark":  {Name: "benchmark", Verdict: state.CheckPass},
		"apply-gate": {Name: "apply-gate", Verdict: state.CheckPass},
	}, nil
}

// budgetTestAgent is the one agent every request-budget test assembles.
const budgetTestAgent = event.AgentID("agent-budget")

// budgetTestDrive is one driven turn beside the provider that served it.
type budgetTestDrive struct {
	run      *Run
	provider *snapshotTestModel
	turn     agent.Turn
	err      error
}

// budgetTestRun assembles one agent over the scripted provider, writes the
// declared prompt body into a prompt file when one is named, and drives one
// invocation at the test session.
func budgetTestRun(t *testing.T, ctx context.Context, spec config.AgentSpec, promptBody, input, session string, opts ...Option) *budgetTestDrive {
	t.Helper()
	if promptBody != "" {
		spec.Files = append(spec.Files, budgetTestFileRef(t, "system.md", promptBody, config.FileKindPrompt))
	}
	return budgetTestDriveSpec(t, ctx, spec, input, session, nil, opts...)
}

// budgetTestFileRef writes one declared file and answers its reference.
func budgetTestFileRef(t *testing.T, name, body string, kind config.FileKind) config.FileRef {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write the budget file %s: %v", name, err)
	}
	return config.FileRef{Path: path, Kind: kind}
}

// budgetTestSkillFile writes one skill body as the skill framework indexes it:
// a folder named for the skill beside its SKILL.md, so the request boundary's
// skill repository resolves the declared reference by name.
func budgetTestSkillFile(t *testing.T, name, body string) config.FileRef {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create the budget skill %s: %v", name, err)
	}
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write the budget skill %s: %v", name, err)
	}
	return config.FileRef{Path: path, Kind: config.FileKindSkill}
}

// budgetTestDriveSpec assembles one declared agent and drives one invocation,
// running the preparation over the assembled run before the drive starts. The
// preparation is how a test attaches a projection the boundary must present.
func budgetTestDriveSpec(t *testing.T, ctx context.Context, spec config.AgentSpec, input, session string, prepare func(*Run), opts ...Option) *budgetTestDrive {
	t.Helper()
	if spec.ID == "" {
		spec.ID = string(budgetTestAgent)
	}
	if spec.Model == "" {
		spec.Model = "model-budget"
	}
	provider := &snapshotTestModel{answer: boundaryAnchorAnswer("the budget test answer")}
	decl := &config.Declaration{Entry: spec.ID, Agents: []config.AgentSpec{spec}}
	options := append([]Option{WithGovernance(snapshotTestGovernance{})}, opts...)
	run, err := Assemble(ctx, decl, map[event.AgentID]NativeAgent{
		event.AgentID(spec.ID): {Model: provider},
	}, options...)
	if err != nil {
		t.Fatalf("assemble the budget runtime: %v", err)
	}
	if prepare != nil {
		prepare(run)
	}
	drive := &budgetTestDrive{run: run, provider: provider}
	drive.turn, drive.err = run.Invoke(ctx, InvokeRequest{
		InvocationID: event.InvocationID("inv-" + session),
		Address:      event.Address{AgentID: event.AgentID(spec.ID), SessionID: event.SessionID(session)},
		Input:        []model.Message{{Role: model.RoleUser, Content: input}},
	})
	return drive
}

// budgetTestAttach registers one projection under the drive's session chain.
func budgetTestAttach(t *testing.T, run *Run, session string, window FoldWindow, projection *replay.ReplayProjection) {
	t.Helper()
	addr := event.Address{AgentID: budgetTestAgent, SessionID: event.SessionID(session)}
	if err := run.AttachReplay(agent.RequestChain{Address: addr}, window, projection); err != nil {
		t.Fatalf("attach the budget projection: %v", err)
	}
}

// budgetTestProjection answers a projection holding the given entries in order.
func budgetTestProjection(ctx context.Context, contents ...string) *replay.ReplayProjection {
	projection := replay.NewReplayProjection()
	for i, content := range contents {
		projection.Append(ctx, replay.ProjectionEntry{
			Key:     event.EventID(fmt.Sprintf("budget-entry-%d", i+1)),
			Type:    event.TypeExternalInput,
			Content: content,
		})
	}
	return projection
}

// requests reports the requests the provider served, in order.
func (d *budgetTestDrive) requests() []model.Request {
	d.provider.mu.Lock()
	defer d.provider.mu.Unlock()
	return append([]model.Request(nil), d.provider.requests...)
}

// oneRequest answers the one request the provider served.
func (d *budgetTestDrive) oneRequest(t *testing.T, label string) model.Request {
	t.Helper()
	requests := d.requests()
	if len(requests) != 1 {
		t.Fatalf("%s: provider requests = %d, want exactly one (failure=%q)", label, len(requests), d.failureText())
	}
	return requests[0]
}

// failureText joins the invocation error and the turn failure of a drive.
func (d *budgetTestDrive) failureText() string {
	return strings.TrimSpace(strings.Join(nonEmptyStrings(errText(d.err), d.turn.Failure), " "))
}

// budgetTestPromptBody renders one prompt body of the named size behind a
// unique marker the request assertions search for.
func budgetTestPromptBody(marker string, size int) string {
	line := marker + " "
	return strings.Repeat(line, size/len(line)+1)[:size]
}

// TestSymptomAnchorOutputLimitServed pins the output limit a declaration serves.
//   - a declared max_tokens reaches the provider as the output limit
//   - a declaration that names none leaves the served limit absent, so no undeclared reserve stands in for it
//
// 契约: docs/wiki/agent/agent-architecture.md#request-budget
func TestSymptomAnchorOutputLimitServed(t *testing.T) {
	ctx := context.Background()
	t.Run("a declared output limit reaches the provider", func(t *testing.T) {
		const outputLimit = 8000
		drive := budgetTestRun(t, ctx, config.AgentSpec{ContextWindow: 128000, MaxTokens: outputLimit}, "", "the output limit input", "session-output-limit-served")
		request := drive.oneRequest(t, "output limit served")
		if request.GenerationConfig.MaxTokens == nil || *request.GenerationConfig.MaxTokens != outputLimit {
			t.Fatalf("served output limit = %v, want the declared %d", request.GenerationConfig.MaxTokens, outputLimit)
		}
	})
	t.Run("no declaration leaves the output limit absent", func(t *testing.T) {
		drive := budgetTestRun(t, ctx, config.AgentSpec{ContextWindow: 128000}, "", "the output limit baseline input", "session-output-limit-baseline")
		request := drive.oneRequest(t, "output limit baseline")
		if request.GenerationConfig.MaxTokens != nil {
			t.Fatalf("served output limit = %d, want nil when none is declared", *request.GenerationConfig.MaxTokens)
		}
	})
}

// TestFoldWindowSemanticsUnchanged pins the fold window and its defaults.
// - ContextWindow is the fold denominator and projection assembly bound
// - unset fold settings use declaration defaults without inventing a window
//
// 契约: docs/wiki/agent/agent-architecture.md#request-budget
func TestFoldWindowSemanticsUnchanged(t *testing.T) {
	ctx := context.Background()
	window := normalizeFoldWindow(FoldWindow{ContextWindow: 100})
	if window.CompressThreshold != config.DefaultCompressThreshold {
		t.Fatalf("compression threshold = %v, want the declaration default %v", window.CompressThreshold, config.DefaultCompressThreshold)
	}
	if window.KeepRecentTasks != config.DefaultKeepRecentTasks {
		t.Fatalf("kept recent tasks = %d, want the declaration default %d", window.KeepRecentTasks, config.DefaultKeepRecentTasks)
	}
	if got, want := (FoldWindow{ContextWindow: 100}).VolumeThresholdBytes(), int(float64(100*replay.BudgetCharsPerToken)*config.DefaultCompressThreshold); got != want {
		t.Fatalf("volume threshold = %d bytes, want %d", got, want)
	}

	third := strings.Repeat("the third projected line is long enough that the 100-token context window cannot keep it whole. ", 8)
	projection := budgetTestProjection(ctx,
		"the first projected line",
		"the second projected line",
		third,
	)
	expected, err := projection.AssembleBudget(ctx, 100)
	if err != nil {
		t.Fatalf("assemble the context window: %v", err)
	}
	if len(expected) < 2 {
		t.Fatalf("the fold window presented %d entries, want the first two at least", len(expected))
	}

	session := "session-budget-fold"
	drive := budgetTestDriveSpec(t, ctx, config.AgentSpec{
		ContextWindow: 10000,
		MaxTokens:     1,
		Files: []config.FileRef{
			budgetTestFileRef(t, "system.md", "you are terse.", config.FileKindPrompt),
		},
	}, "fold input", session, func(run *Run) {
		budgetTestAttach(t, run, session, FoldWindow{ContextWindow: 100}, projection)
	})
	request := drive.oneRequest(t, "fold window")
	if want := len(expected) + 2; len(request.Messages) != want {
		t.Fatalf("the request carries %d messages, want the %d context-window entries, the input and the trailing dynamic system (%d)", len(request.Messages), len(expected), want)
	}
	for i, entry := range expected {
		want := replay.TicketOf(entry.Key, entry.Type) + " " + entry.Content
		if request.Messages[i].Content != want {
			t.Fatalf("projected entry %d = %q, want %q: the context window must present the projection it always did, under the ticket injection", i, boundaryAnchorPreview(request.Messages[i].Content, 120), boundaryAnchorPreview(want, 120))
		}
	}
	for _, message := range request.Messages {
		if strings.Contains(message.Content, third) {
			t.Fatalf("the request carries the third entry whole, but the 100-token context window could not: %q", boundaryAnchorPreview(message.Content, 120))
		}
	}
}

// budgetTestCarries reports whether one request holds a marker in any message.
func budgetTestCarries(request model.Request, marker string) bool {
	for _, message := range request.Messages {
		if strings.Contains(message.Content, marker) {
			return true
		}
	}
	return false
}

// attachBudgetProjection answers the preparation that registers one projection
// under the drive's session chain.
func attachBudgetProjection(t *testing.T, session string, projection *replay.ReplayProjection, window FoldWindow) func(*Run) {
	t.Helper()
	return func(run *Run) {
		budgetTestAttach(t, run, session, window, projection)
	}
}

// snapshotTestAgent is the agent the generation-snapshot checks assemble.
const snapshotTestAgent = event.AgentID("agent-snapshot")

// snapshotTestGeneration assembles one published generation of the snapshot
// checks and answers the run beside the boundary a request of that generation
// is assembled over. The two generations differ in exactly the two faces the
// assembly reads from the declaration: the environment block and the context
// window the assembly bound is measured against.
type snapshotTestGeneration struct {
	run      *Run
	boundary agent.RequestBoundary
	natives  map[event.AgentID]NativeAgent
	files    []config.FileRef
}

// snapshotTestGenerations assembles the run on its first generation: an agent
// declaring the environment block under a narrow window, at one session.
func snapshotTestGenerations(t *testing.T, ctx context.Context) snapshotTestGeneration {
	t.Helper()
	first := config.AgentSpec{
		ID:            string(snapshotTestAgent),
		Model:         "model-snapshot",
		ContextWindow: 4096,
		MaxTokens:     1,
		Files:         []config.FileRef{budgetTestFileRef(t, "system.md", "snapshot generation one prompt", config.FileKindPrompt)},
	}
	natives := map[event.AgentID]NativeAgent{snapshotTestAgent: {Model: &snapshotTestModel{answer: boundaryAnchorAnswer("the snapshot answer")}}}
	run, err := Assemble(ctx, &config.Declaration{Entry: string(snapshotTestAgent), Agents: []config.AgentSpec{first}}, natives,
		WithGovernance(snapshotTestGovernance{}))
	if err != nil {
		t.Fatalf("assemble the snapshot runtime: %v", err)
	}
	run.mu.Lock()
	binding, published := run.current.Agents[snapshotTestAgent]
	run.mu.Unlock()
	if !published {
		t.Fatalf("no published binding of agent %s, want the assembled generation's binding", snapshotTestAgent)
	}
	return snapshotTestGeneration{
		run: run,
		boundary: agent.RequestBoundary{
			Agent:   snapshotTestAgent,
			Chain:   agent.RequestChain{Address: event.Address{AgentID: snapshotTestAgent, SessionID: "session-snapshot-generation"}},
			Binding: binding,
		},
		natives: natives,
		files:   first.Files,
	}
}

// next publishes the second generation of the same agent: it declares no
// environment block and a window of a different size, so every face the
// assembly reads from the declaration changes under it.
func (g snapshotTestGeneration) next(t *testing.T, ctx context.Context) {
	t.Helper()
	second := config.AgentSpec{
		ID:            string(snapshotTestAgent),
		Model:         "model-snapshot",
		ContextWindow: 65536,
		MaxTokens:     1,
		Files:         g.files,
		Tools:         []config.ToolRef{{Name: "docs", Endpoint: "http://mcp.next"}},
	}
	if _, err := g.run.Publish(ctx, &config.Declaration{Entry: string(snapshotTestAgent), Agents: []config.AgentSpec{second}}, g.natives); err != nil {
		t.Fatalf("publish the next generation: %v", err)
	}
	if spec := g.run.agentSpecOf(snapshotTestAgent); spec.ContextWindow != 65536 {
		t.Fatalf("spec in effect = %+v, want the later generation published", spec)
	}
}

// TestRequestSingleGenerationSnapshot pins one generation binding per request assembly.
//   - the assembly began on a generation that declares the environment block
//   - the generation published while it assembled declares none
//   - the block the request carries is still the one the assembly began on
//
// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
func TestRequestSingleGenerationSnapshot(t *testing.T) {
	ctx := context.Background()
	generation := snapshotTestGenerations(t, ctx)
	assembly := generation.run.beginRequestAssembly(generation.boundary)

	generation.next(t, ctx)

	view, err := assembly.assemble(ctx)
	if err != nil {
		t.Fatalf("assemble the request that began before the publication: %v", err)
	}
	if !strings.Contains(view.DynamicSystem, "## Environment") {
		t.Fatalf("dynamic section = %q, want the environment block of the generation the assembly began on", view.DynamicSystem)
	}
	if !strings.Contains(view.DynamicSystem, "- agent: "+string(snapshotTestAgent)) {
		t.Fatalf("dynamic section = %q, want the block naming the agent the assembly began on", view.DynamicSystem)
	}
}

// TestRequestToolAndSkillFacesStayOnTheStartingGeneration pins the tool face and the skill face of one assembly to the generation the assembly began on.
//   - the two faces are exactly those a publication could otherwise mix into one request
//   - the assembly began on a generation declaring the skill "alpha" beside the tool "tool-a"
//   - the generation published while it assembled declares "beta" beside "tool-b"
//   - the block the request carries still names alpha and tool-a, and the visible skill face it answers is the starting generation's alone
//   - the capture of a driven generation reports the tool face the block names, so a captured request reads the generation that served it
//
// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
func TestRequestToolAndSkillFacesStayOnTheStartingGeneration(t *testing.T) {
	facesAgent := event.AgentID("agent-snapshot-faces")
	prompt := budgetTestFileRef(t, "system.md", "snapshot face prompt", config.FileKindPrompt)
	alpha := budgetTestSkillFile(t, "alpha", "alpha body")
	beta := budgetTestSkillFile(t, "beta", "beta body")
	nativeOf := func(tool string) map[event.AgentID]NativeAgent {
		return map[event.AgentID]NativeAgent{facesAgent: {
			Model: &snapshotTestModel{answer: func(*model.Request) *model.Response {
				return &model.Response{
					Choices: []model.Choice{{Message: model.Message{Role: model.RoleAssistant, Content: "settled"}}},
					Done:    true,
				}
			}},
			Tools: []trpctool.CallableTool{&snapshotTestTool{name: tool, output: tool + "-out"}},
		}}
	}
	declarationOf := func(skill config.FileRef) *config.Declaration {
		return &config.Declaration{Entry: string(facesAgent), Agents: []config.AgentSpec{{
			ID:            string(facesAgent),
			Model:         "model-snapshot",
			ContextWindow: 4096,
			MaxTokens:     1,
			Files:         []config.FileRef{prompt, skill},
		}}}
	}

	t.Run("the block and the visible skill face of one assembly stay on its generation", func(t *testing.T) {
		ctx := context.Background()
		run, err := Assemble(ctx, declarationOf(alpha), nativeOf("tool-a"), WithGovernance(snapshotTestGovernance{}))
		if err != nil {
			t.Fatalf("assemble the snapshot runtime: %v", err)
		}
		run.mu.Lock()
		binding, published := run.current.Agents[facesAgent]
		run.mu.Unlock()
		if !published {
			t.Fatalf("no published binding of agent %s, want the assembled generation's binding", facesAgent)
		}
		assembly := run.beginRequestAssembly(agent.RequestBoundary{
			Agent:   facesAgent,
			Chain:   agent.RequestChain{Address: event.Address{AgentID: facesAgent, SessionID: "session-snapshot-faces"}},
			Binding: binding,
		})

		if _, err := run.Publish(ctx, declarationOf(beta), nativeOf("tool-b")); err != nil {
			t.Fatalf("publish the next generation: %v", err)
		}

		view, err := assembly.assemble(ctx)
		if err != nil {
			t.Fatalf("assemble the request that began before the publication: %v", err)
		}
		if !strings.Contains(view.DynamicSystem, "- tools: skill_load, tool-a") {
			t.Fatalf("dynamic section = %q, want the tool face of the generation the assembly began on", view.DynamicSystem)
		}
		if strings.Contains(view.DynamicSystem, "tool-b") {
			t.Fatalf("dynamic section = %q, want no tool of the generation published while it assembled", view.DynamicSystem)
		}
		if !strings.Contains(view.DynamicSystem, "- skills: alpha") {
			t.Fatalf("dynamic section = %q, want the skill face of the generation the assembly began on", view.DynamicSystem)
		}
		if strings.Contains(view.DynamicSystem, "beta") {
			t.Fatalf("dynamic section = %q, want no skill of the generation published while it assembled", view.DynamicSystem)
		}
		if len(view.VisibleSkills) != 1 || view.VisibleSkills[0] != "alpha" {
			t.Fatalf("visible skills = %v, want the starting generation's own alpha alone", view.VisibleSkills)
		}
	})

	t.Run("the capture of a driven generation reports the tool face it served", func(t *testing.T) {
		ctx := context.Background()
		run, err := Assemble(ctx, declarationOf(alpha), nativeOf("tool-a"),
			WithGovernance(snapshotTestGovernance{}), WithCapture(snapshotTestCapture(t)))
		if err != nil {
			t.Fatalf("assemble the snapshot runtime: %v", err)
		}
		if _, err := run.Invoke(ctx, InvokeRequest{
			InvocationID: "inv-snapshot-faces",
			Episode:      "ep-snapshot-faces",
			Address:      event.Address{AgentID: facesAgent, SessionID: "session-snapshot-faces"},
			Input:        []model.Message{{Role: model.RoleUser, Content: "settle without a call"}},
		}); err != nil {
			t.Fatalf("invoke the assembled run: %v", err)
		}
		if _, err := run.Publish(ctx, declarationOf(beta), nativeOf("tool-b")); err != nil {
			t.Fatalf("publish the next generation: %v", err)
		}
		records := run.RequestSnapshots()
		if len(records) == 0 {
			t.Fatal("capture holds no request snapshot, want the snapshot of the served decision")
		}
		for i, record := range records {
			tools := make([]string, 0, len(record.Snapshot.VisibleTools))
			for _, tool := range record.Snapshot.VisibleTools {
				tools = append(tools, tool.Name)
			}
			if !slices.Contains(tools, "tool-a") {
				t.Fatalf("snapshot %d visible tools = %v, want the tool face of the generation that served it", i, tools)
			}
			if slices.Contains(tools, "tool-b") {
				t.Fatalf("snapshot %d visible tools = %v, want no tool of the generation published after it served", i, tools)
			}
			if len(record.Snapshot.VisibleSkills) != 1 || record.Snapshot.VisibleSkills[0].Name != "alpha" {
				t.Fatalf("snapshot %d visible skills = %v, want the skill face of the generation that served it", i, record.Snapshot.VisibleSkills)
			}
		}
	})
}

// TestRequestSnapshotNotCachedAcrossRequests pins the snapshot as per-assembly only.
//   - the first request carries the environment block its generation declares
//   - after a publication the same boundary assembles a second request
//   - the second carries no block, because the new generation declares none
//
// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
func TestRequestSnapshotNotCachedAcrossRequests(t *testing.T) {
	ctx := context.Background()
	generation := snapshotTestGenerations(t, ctx)
	first, err := generation.run.requestBoundary(ctx, generation.boundary)
	if err != nil {
		t.Fatalf("assemble the first request: %v", err)
	}
	if !strings.Contains(first.DynamicSystem, "## Environment") {
		t.Fatalf("first dynamic section = %q, want the environment block the generation declares", first.DynamicSystem)
	}
	generation.next(t, ctx)

	second, err := generation.run.requestBoundary(ctx, generation.boundary)
	if err != nil {
		t.Fatalf("assemble the request that begins after the publication: %v", err)
	}
	if !strings.Contains(second.DynamicSystem, "- mcp: docs@http://mcp.next") {
		t.Fatalf("second dynamic section = %q, want updated generation MCP inventory without stale snapshot caching", second.DynamicSystem)
	}
}

// TestPresentedEntriesCarryTheirEventKeyTicket pins the injection of the fact address.
//   - an entry carrying a committed fact key presents its material behind [evt_<key>|<type>]
//   - the key and the type are the entry's own, so the ticket addresses the fact the material came from
//   - the material behind the ticket is the presentation the entry already had, unchanged
//   - an entry presenting no material states no ticket: the address is owed to material the request carries
//
// 契约: docs/wiki/agent/agent-architecture.md#context-management
func TestPresentedEntriesCarryTheirEventKeyTicket(t *testing.T) {
	input := replay.ProjectionEntry{Key: "e-1", Type: event.TypeExternalInput, Content: "the committed input"}
	if got, want := presentedProjectionContent(input), "[evt_e-1|external_input] the committed input"; got != want {
		t.Fatalf("the presented input = %q, want %q: the material travels with the address of the fact it came from", got, want)
	}
	command := replay.ProjectionEntry{Key: "e-2-call", Type: event.TypeActionCommand, Content: "ok"}
	if got, want := presentedProjectionContent(command), "[evt_e-2-call|action_command] ok"; got != want {
		t.Fatalf("the presented call = %q, want %q: the frozen type of the entry, not a type of the presentation's own", got, want)
	}
	empty := replay.ProjectionEntry{Key: "e-3", Type: event.TypeAgentOutput, Content: ""}
	if got := presentedProjectionContent(empty); got != "" {
		t.Fatalf("the presented empty entry = %q, want the empty presentation: a ticket alone would promise a read of material the model never saw", got)
	}
	hint := replay.ProjectionEntry{Key: "-recovery", Type: replay.ProjectionTypeRecoveryHint, Content: "recovery: replayed 3 entries"}
	if got := presentedProjectionContent(hint); got != hint.Content {
		t.Fatalf("the recovery hint = %q, want it as the assembly wrote it %q: the hint names no fact", got, hint.Content)
	}
}

// TestTheKeyInjectionAddsNoSecondTicket pins the injection's idempotence.
//   - content already opening with a ticket is presented as it stands
//   - no second ticket is appended, so a ticket the model imitated and fed back is never doubled
func TestTheKeyInjectionAddsNoSecondTicket(t *testing.T) {
	kept := replay.ProjectionEntry{Key: "e-4", Type: event.TypeExternalInput, Content: "[evt_e-4|external_input] the imitated line"}
	if got := presentedProjectionContent(kept); got != kept.Content {
		t.Fatalf("the entry opening with a ticket = %q, want it unchanged %q", got, kept.Content)
	}
	if got := strings.Count(presentedProjectionContent(kept), "[evt_"); got != 1 {
		t.Fatalf("the presented entry carries %d ticket(s), want the one it already had", got)
	}
}

// TestAProductEntryGetsNoSyntheticTicket pins what the injection leaves alone.
//   - a segment fold and a history summary carry a synthetic key, so neither is given a ticket
//   - the product text presents itself: its lines name the facts it folded, or it is the summary
//   - no [evt_-seg-…] or [evt_-hist-…] address appears, so the model is never handed a ticket that answers missing
func TestAProductEntryGetsNoSyntheticTicket(t *testing.T) {
	fold := replay.ProjectionEntry{
		Key:     "-seg-abc123",
		Type:    replay.ProjectionTypeSegmentFold,
		Summary: "segment fold",
		Content: "[10-01 10:00|gen:2] [evt_e-1-plan|thinking_plan] thinking_plan: plan",
	}
	if got := presentedProjectionContent(fold); got != fold.Content {
		t.Fatalf("the presented segment fold = %q, want its own lines %q", got, fold.Content)
	}
	summary := replay.ProjectionEntry{Key: "-hist-abc123", Type: replay.ProjectionTypeHistorySummary, Summary: "the store", Content: "the earlier turns"}
	if got, want := presentedProjectionContent(summary), "the store: the earlier turns"; got != want {
		t.Fatalf("the presented history summary = %q, want the summary read %q", got, want)
	}
	for _, product := range []replay.ProjectionEntry{fold, summary} {
		presented := presentedProjectionContent(product)
		for _, form := range []string{"[evt_-seg-", "[evt_-hist-"} {
			if strings.Contains(presented, form) {
				t.Fatalf("the presented product %s carries the synthetic-key ticket %q: that address answers missing", product.Key, form)
			}
		}
	}
}

// TestProjectionBudgetStillTruncates pins the assembly bound one served request keeps.
//
// - a history entry larger than the declared context_window is presented at its recall ticket, never whole
// - the request is served under that window: the window bounds presentation and never refuses the request
// - both turns run over the declared provider, so the second request's projection is the history the first turn committed
// - the age fold is disabled for the agent, so the oversized entry reaches the presentation unfinished
// - an entry the fold already ate would leave the bound nothing to trim, and the anchor nothing to prove
//
// 契约: docs/wiki/agent/agent-architecture.md#request-budget
func TestProjectionBudgetStillTruncates(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	const window = 256
	const tail = "the tail of the oversized history line the declared window cannot carry"
	oversized := strings.Repeat("the oversized history line of the projection budget anchor. ", 64) + tail
	provider := &snapshotTestModel{answer: boundaryAnchorAnswer("the projection budget answer")}
	spec := config.AgentSpec{
		ID:            string(budgetTestAgent),
		Model:         "model-budget",
		ContextWindow: window,
		Plugins:       []string{"-" + AgeFoldPluginName},
	}
	run, err := Assemble(ctx, &config.Declaration{Entry: spec.ID, Agents: []config.AgentSpec{spec}},
		map[event.AgentID]NativeAgent{event.AgentID(spec.ID): {Model: provider}},
		WithGovernance(snapshotTestGovernance{}))
	if err != nil {
		t.Fatalf("assemble the projection budget runtime: %v", err)
	}
	addr := event.Address{AgentID: event.AgentID(spec.ID), SessionID: "session-projection-budget"}

	opening, err := run.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-projection-budget-1",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: oversized}},
	})
	if err != nil || opening.Terminal != model.KindCompleted {
		t.Fatalf("the opening turn of the oversized history was not served: terminal=%v, invoke err=%v, failure=%q; "+
			"the declared window of %d tokens bounds the projection a request presents and never refuses the request",
			opening.Terminal, err, strings.TrimSpace(strings.Join(nonEmptyStrings(errText(err), opening.Failure), " ")), window)
	}

	second, err := run.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-projection-budget-2",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "drive the projection budget anchor"}},
	})
	if err != nil || second.Terminal != model.KindCompleted {
		t.Fatalf("the turn presenting the oversized history was not served: terminal=%v, invoke err=%v, failure=%q; "+
			"the declared window of %d tokens must bound the projection instead of refusing the request",
			second.Terminal, err, strings.TrimSpace(strings.Join(nonEmptyStrings(errText(err), second.Failure), " ")), window)
	}

	provider.mu.Lock()
	requests := append([]model.Request(nil), provider.requests...)
	provider.mu.Unlock()
	if len(requests) < 2 {
		t.Fatalf("the provider served %d request(s), want the opening turn's request beside the one presenting its history", len(requests))
	}
	request := requests[len(requests)-1]
	if budgetTestCarries(request, tail) {
		t.Fatalf("the served request carries the %d-byte history entry whole under a %d-token window: the assembly bound must present it at its ticket instead\nrequest messages=%s",
			len(oversized), window, boundaryAnchorRequestSizes(request))
	}
	tickets := 0
	for _, message := range request.Messages {
		if strings.Contains(message.Content, "[evt_") {
			tickets++
		}
	}
	if tickets == 0 {
		t.Fatalf("the served request carries no recall ticket: the whole history entry is over the %d-token window and must be presented at the ticket addressing it, not dropped without an address\nrequest messages=%s",
			window, boundaryAnchorRequestSizes(request))
	}
}

// TestRequestSendsWholeAfterFold pins the request a turn is served with under the declared window.
//
// - the declaration fixes a 10 KB prompt beside a 1024-token window, so the request measures several times the window
// - the second turn is served rather than refused: no total token estimate gates a request
// - the served request carries the whole fixed prompt, byte for byte
// - the folded projection of the first turn travels beside it, so the history reaches the model under the one bound the window places on it
//
// 契约: docs/wiki/agent/agent-architecture.md#request-budget
func TestRequestSendsWholeAfterFold(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	const window = 1024
	const historyMarker = "the first turn marker the folded projection presents"
	prompt := budgetTestPromptBody("whole-request-prompt-marker", 10<<10)
	session := "session-whole-request"
	opening := budgetTestRun(t, ctx, config.AgentSpec{ContextWindow: window}, prompt, historyMarker, session)
	if opening.turn.Terminal != model.KindCompleted || opening.err != nil {
		t.Fatalf("the opening turn was not served: terminal=%v, invoke err=%v, failure=%q",
			opening.turn.Terminal, opening.err, opening.failureText())
	}

	addr := event.Address{AgentID: budgetTestAgent, SessionID: event.SessionID(session)}
	second, err := opening.run.Invoke(ctx, InvokeRequest{
		InvocationID: "inv-" + event.InvocationID(session) + "-second",
		Address:      addr,
		Input:        []model.Message{{Role: model.RoleUser, Content: "drive the whole-request anchor"}},
	})
	if err != nil || second.Terminal != model.KindCompleted {
		t.Fatalf("the turn presenting the folded history was not served: terminal=%v, invoke err=%v, failure=%q; "+
			"a %d-token window bounds the projection a request presents and never refuses the request",
			second.Terminal, err, strings.TrimSpace(strings.Join(nonEmptyStrings(errText(err), second.Failure), " ")), window)
	}

	requests := opening.requests()
	if len(requests) < 2 {
		t.Fatalf("the provider served %d request(s), want the opening turn's request beside the one presenting its history", len(requests))
	}
	request := requests[len(requests)-1]

	whole := false
	for _, message := range request.Messages {
		if message.Role == model.RoleSystem && strings.HasPrefix(message.Content, prompt) {
			whole = true
		}
	}
	if !whole {
		t.Fatalf("no message of the served request carries the %d-byte fixed prompt whole: the request must send the prompt as it was read, whatever it measures\nrequest messages=%s",
			len(prompt), boundaryAnchorRequestSizes(request))
	}
	if !budgetTestCarries(request, historyMarker) {
		t.Fatalf("the served request carries no material of the turn before it: the folded projection must present the history\nrequest messages=%s",
			boundaryAnchorRequestSizes(request))
	}

	estimated := 0
	for _, message := range request.Messages {
		estimated += 4 + (len(message.Content)+replay.BudgetCharsPerToken-1)/replay.BudgetCharsPerToken
	}
	if estimated <= window {
		t.Fatalf("the served request measures %d tokens under a %d-token window: the anchor must reproduce a request the window cannot carry, or it proves nothing",
			estimated, window)
	}
}

// boundaryAnchorRequestSizes renders the message sizes of one request, so a
// failure states what the request carried without pasting the material.
func boundaryAnchorRequestSizes(request model.Request) string {
	sizes := make([]string, 0, len(request.Messages))
	for _, message := range request.Messages {
		sizes = append(sizes, fmt.Sprintf("%s:%d", message.Role, len(message.Content)))
	}
	return "[" + strings.Join(sizes, " ") + "]"
}
