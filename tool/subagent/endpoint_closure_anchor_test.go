package subagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// w4ForbiddenReferences audits the package sources for the retired island
// symbols and forbidden reverse imports.
func w4ForbiddenReferences(t *testing.T, root string) []string {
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
		"Agents" + "File",
		"agents" + "_file",
		"loadAgents" + "File",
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

// w4Builder builds one static subagent builder for the package anchors.
func w4Builder() Builder {
	return Builder{Model: func(_ context.Context, name string) (model.Model, error) {
		return &c8StaticModel{name: name, answer: "w4 static answer"}, nil
	}}
}

// w4DelegationState is the shared state of the package delegation stubs.
type w4DelegationState struct {
	mu             sync.Mutex
	next           int
	admissions     []agent.Delegation
	rounds         []agent.DelegatedInput
	terminals      []task.Status
	bodies         []string
	settleAttempts int
	submitAnswer   agent.DelegatedAnswer
	submitErr      error
	settleErr      error
	blocking       bool
	entered        chan struct{}
	cancelObserved chan struct{}
	release        chan struct{}
	enteredOnce    sync.Once
	cancelOnce     sync.Once
}

// newW4DelegationState returns a delegation state with fresh blocking channels.
func newW4DelegationState() *w4DelegationState {
	return &w4DelegationState{
		entered:        make(chan struct{}),
		cancelObserved: make(chan struct{}),
		release:        make(chan struct{}),
	}
}

// delegate admits one fresh task for the call.
func (s *w4DelegationState) delegate(_ context.Context, req agent.Delegation) (task.AdmissionReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.admissions = append(s.admissions, req)
	s.next++
	return task.AdmissionReceipt{
		CallID:   req.CallID,
		TaskID:   event.TaskID(fmt.Sprintf("w4-task-%d", s.next)),
		Accepted: true,
		Kind:     task.AdmissionFresh,
	}, nil
}

// complete records one terminal settlement and returns the configured failure.
func (s *w4DelegationState) complete(_ context.Context, _ event.TaskID, status task.Status, text string) (task.Notice, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.terminals = append(s.terminals, status)
	s.bodies = append(s.bodies, text)
	s.settleAttempts++
	return task.Notice{}, s.settleErr
}

// submit serves one round or blocks until the context is cancelled.
func (s *w4DelegationState) submit(ctx context.Context, in agent.DelegatedInput) (agent.DelegatedAnswer, error) {
	s.mu.Lock()
	s.rounds = append(s.rounds, in)
	blocking := s.blocking
	answer := s.submitAnswer
	submitErr := s.submitErr
	s.mu.Unlock()
	if blocking {
		s.enteredOnce.Do(func() { close(s.entered) })
		<-ctx.Done()
		s.cancelOnce.Do(func() { close(s.cancelObserved) })
		<-s.release
		return agent.DelegatedAnswer{Status: task.StatusCancelled}, nil
	}
	if submitErr != nil {
		return agent.DelegatedAnswer{}, submitErr
	}
	if answer.Status == task.StatusUnknown {
		answer = agent.DelegatedAnswer{Status: task.StatusSettled, Body: "w4-settled"}
	}
	return answer, nil
}

// setSettleErr fixes the error the settlement writes answer.
func (s *w4DelegationState) setSettleErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settleErr = err
}

// setSubmit fixes the round answer or error one Submit answers.
func (s *w4DelegationState) setSubmit(answer agent.DelegatedAnswer, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.submitAnswer = answer
	s.submitErr = err
}

// setBlocking makes the next Submit wait for cancellation.
func (s *w4DelegationState) setBlocking(blocking bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blocking = blocking
}

// admissionCount reports how many tasks the stub admitted.
func (s *w4DelegationState) admissionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.admissions)
}

// terminalCount reports how many settlement writes the stub received.
func (s *w4DelegationState) terminalCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.terminals)
}

// terminalAt reports the status of the n-th settlement write.
func (s *w4DelegationState) terminalAt(n int) task.Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n < 0 || n >= len(s.terminals) {
		return task.StatusUnknown
	}
	return s.terminals[n]
}

// bodyAt reports the text of the n-th settlement write.
func (s *w4DelegationState) bodyAt(n int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n < 0 || n >= len(s.bodies) {
		return ""
	}
	return s.bodies[n]
}

// roundAt reports the n-th submitted delegated input.
func (s *w4DelegationState) roundAt(n int) agent.DelegatedInput {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n < 0 || n >= len(s.rounds) {
		return agent.DelegatedInput{}
	}
	return s.rounds[n]
}

// w4ResultDelegation is a delegation stub carrying the result-body extension.
type w4ResultDelegation struct {
	state *w4DelegationState
}

// Delegate forwards the admission.
func (d *w4ResultDelegation) Delegate(ctx context.Context, req agent.Delegation) (task.AdmissionReceipt, error) {
	return d.state.delegate(ctx, req)
}

// Complete records one terminal without a body.
func (d *w4ResultDelegation) Complete(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID) (task.Notice, error) {
	return d.state.complete(ctx, taskID, status, "")
}

// CompleteWithResult records one terminal beside its result text.
func (d *w4ResultDelegation) CompleteWithResult(ctx context.Context, taskID event.TaskID, status task.Status, _ event.EventID, text string) (task.Notice, error) {
	return d.state.complete(ctx, taskID, status, text)
}

// Submit serves one round through the shared state.
func (d *w4ResultDelegation) Submit(ctx context.Context, in agent.DelegatedInput) (agent.DelegatedAnswer, error) {
	return d.state.submit(ctx, in)
}

// w4PlainDelegation is a delegation stub without the result-body extension.
type w4PlainDelegation struct {
	state *w4DelegationState
}

// Delegate forwards the admission.
func (d *w4PlainDelegation) Delegate(ctx context.Context, req agent.Delegation) (task.AdmissionReceipt, error) {
	return d.state.delegate(ctx, req)
}

// Complete records one terminal.
func (d *w4PlainDelegation) Complete(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID) (task.Notice, error) {
	return d.state.complete(ctx, taskID, status, "")
}

// Submit serves one round through the shared state.
func (d *w4PlainDelegation) Submit(ctx context.Context, in agent.DelegatedInput) (agent.DelegatedAnswer, error) {
	return d.state.submit(ctx, in)
}

// TestSubagentPackageSingleTurnContractWithoutContinuationOrCaptureIslands pins the single-turn tool contract, flow inheritance and lifecycle closure.
func TestSubagentPackageSingleTurnContractWithoutContinuationOrCaptureIslands(t *testing.T) {
	var newTool func(ToolOptions) (*Tool, error) = NewTool
	var newTarget func(TargetOptions) (*Target, error) = NewTarget
	var closeTool func(*Tool, context.Context) error = (*Tool).Close
	var closeTarget func(*Target, context.Context) error = (*Target).Close
	if newTool == nil || newTarget == nil || closeTool == nil || closeTarget == nil {
		t.Fatal("subagent tool signatures did not converge")
	}

	root := c8RepoRoot(t)
	for _, rel := range []string{
		"tool/subagent/continuation.go",
		"tool/subagent/continuation_test.go",
		"tool/subagent/capture.go",
		"tool/subagent/capture_test.go",
		"tool/subagent/agentsfile.go",
		"tool/subagent/agentsfile_test.go",
	} {
		if _, err := os.Stat(filepath.Join(root, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still exists (stat err=%v), want physically deleted", rel, err)
		}
	}
	for _, finding := range w4ForbiddenReferences(t, root) {
		t.Errorf("tool/subagent carries forbidden reference: %s", finding)
	}

	ctx := context.Background()
	builder := w4Builder()
	bound, err := builder.Bind(ctx, &Assembly{Definition: Definition{Name: "worker", Model: "model-worker"}})
	if err != nil {
		t.Fatalf("Builder.Bind without flow: %v", err)
	}
	if bound.Flow != nil {
		t.Errorf("Builder.Bind with nil Flow bound %p, want nil", bound.Flow)
	}
	flow, err := plugin.NewFlow(plugin.Bundle{Name: "w4-flow"})
	if err != nil {
		t.Fatalf("compose builder flow: %v", err)
	}
	withFlow := builder
	withFlow.Flow = flow
	boundFlow, err := withFlow.Bind(ctx, &Assembly{Definition: Definition{Name: "worker", Model: "model-worker"}})
	if err != nil {
		t.Fatalf("Builder.Bind with flow: %v", err)
	}
	if boundFlow.Flow != flow {
		t.Errorf("Builder.Bind with flow = %p, want %p", boundFlow.Flow, flow)
	}

	files := []config.FileRef{{Path: "prompts/worker.md", Kind: config.FileKindPrompt}}
	fileSource := state.NewFileSource(t.TempDir(), nil)
	promptBuilder := builder
	promptBuilder.PromptSource = state.PromptSource{Files: files}
	promptBuilder.FileSource = fileSource
	boundDeclared, err := promptBuilder.Bind(ctx, &Assembly{
		Definition:   Definition{Name: "worker", Model: "model-worker"},
		PromptSource: state.PromptSource{Files: []config.FileRef{{Path: "prompts/declared.md", Kind: config.FileKindPrompt}}},
	})
	if err != nil {
		t.Fatalf("Builder.Bind with declared prompt source: %v", err)
	}
	if len(boundDeclared.PromptSource.Files) != 1 || boundDeclared.PromptSource.Files[0].Path != "prompts/declared.md" {
		t.Errorf("bound prompt source = %+v, want the declared prompt file", boundDeclared.PromptSource)
	}
	if boundDeclared.FileSource != fileSource {
		t.Errorf("bound file source = %p, want %p", boundDeclared.FileSource, fileSource)
	}
	boundFallback, err := promptBuilder.Bind(ctx, &Assembly{Definition: Definition{Name: "worker", Model: "model-worker"}})
	if err != nil {
		t.Fatalf("Builder.Bind with builder prompt source: %v", err)
	}
	if len(boundFallback.PromptSource.Files) != 1 || boundFallback.PromptSource.Files[0].Path != "prompts/worker.md" {
		t.Errorf("bound fallback prompt source = %+v, want the builder prompt file", boundFallback.PromptSource)
	}
	files[0].Path = "prompts/mutated.md"
	if boundFallback.PromptSource.Files[0].Path != "prompts/worker.md" {
		t.Errorf("bound prompt source aliases the builder slice: %+v", boundFallback.PromptSource.Files)
	}

	blockingState := newW4DelegationState()
	blockingState.setBlocking(true)
	tool, err := NewTool(ToolOptions{
		Parent:     &Assembly{Definition: Definition{Name: "caller", Model: "model-caller", Tools: []string{"worker"}}},
		Builder:    builder,
		Delegation: &w4ResultDelegation{state: blockingState},
		Lifecycle:  context.Background(),
	})
	if err != nil {
		t.Fatalf("construct lifecycle tool: %v", err)
	}
	callArgs := []byte(`{"name":"worker","model":"model-worker","prompt":"work","input":"start"}`)
	out, err := tool.Call(c8FrameContext("call-w4-close"), callArgs)
	if err != nil {
		t.Fatalf("call lifecycle tool: %v", err)
	}
	receipt, ok := out.(task.AdmissionReceipt)
	if !ok || !receipt.Accepted || receipt.Kind != task.AdmissionFresh {
		t.Fatalf("lifecycle tool answered %#v, want a fresh admission receipt", out)
	}
	select {
	case <-blockingState.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("delegated round never entered Submit")
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer closeCancel()
	closeDone := make(chan error, 1)
	go func() { closeDone <- tool.Close(closeCtx) }()
	select {
	case <-blockingState.cancelObserved:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not cancel the in-flight delegated round")
	}
	select {
	case err := <-closeDone:
		t.Fatalf("Close returned before the in-flight round drained: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(blockingState.release)
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Close = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not return after the in-flight round drained")
	}
	if got := blockingState.terminalAt(0); got != task.StatusCancelled {
		t.Errorf("cancelled round terminal = %v, want cancelled", got)
	}
	if got := blockingState.terminalCount(); got != 1 {
		t.Errorf("settlement writes after close = %d, want 1", got)
	}
	time.Sleep(20 * time.Millisecond)
	if got := blockingState.terminalCount(); got != 1 {
		t.Errorf("background write landed after Close returned: %d settlements", got)
	}
	afterClose, err := tool.Call(c8FrameContext("call-w4-after-close"), callArgs)
	if err != nil {
		t.Fatalf("call closed tool returned protocol error: %v", err)
	}
	if text, ok := afterClose.(string); !ok || !strings.HasPrefix(text, deniedMarker) || !strings.Contains(text, ErrToolClosed.Error()) {
		t.Errorf("call closed tool answered %#v, want a named closed denial", afterClose)
	}
	if got := blockingState.admissionCount(); got != 1 {
		t.Errorf("admissions after close = %d, want 1", got)
	}
	if err := tool.Close(ctx); err != nil {
		t.Errorf("second Close = %v, want nil", err)
	}

	plainState := newW4DelegationState()
	target, err := NewTarget(TargetOptions{
		Name:        "worker_tool",
		Description: "worker",
		Assembly:    &Assembly{Definition: Definition{Name: "worker", Model: "model-worker"}},
		Builder:     builder,
		Delegation:  &w4PlainDelegation{state: plainState},
	})
	if err != nil {
		t.Fatalf("construct target tool: %v", err)
	}
	if err := target.Close(ctx); err != nil {
		t.Fatalf("close target tool: %v", err)
	}
	targetOut, err := target.Call(c8FrameContext("call-w4-target-closed"), []byte(`{"input":"later"}`))
	if err != nil {
		t.Fatalf("call closed target returned protocol error: %v", err)
	}
	if text, ok := targetOut.(string); !ok || !strings.HasPrefix(text, deniedMarker) || !strings.Contains(text, ErrToolClosed.Error()) {
		t.Errorf("call closed target answered %#v, want a named closed denial", targetOut)
	}
	if got := plainState.admissionCount(); got != 0 {
		t.Errorf("closed target admitted %d tasks, want 0", got)
	}

	timedState := newW4DelegationState()
	timedState.setBlocking(true)
	timedTool, err := NewTool(ToolOptions{
		Parent:     &Assembly{Definition: Definition{Name: "caller", Model: "model-caller", Tools: []string{"worker"}}},
		Builder:    builder,
		Delegation: &w4ResultDelegation{state: timedState},
		Lifecycle:  context.Background(),
	})
	if err != nil {
		t.Fatalf("construct timed lifecycle tool: %v", err)
	}
	if _, err := timedTool.Call(c8FrameContext("call-w4-timeout"), callArgs); err != nil {
		t.Fatalf("call timed lifecycle tool: %v", err)
	}
	select {
	case <-timedState.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed delegated round never entered Submit")
	}
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer shortCancel()
	if closeErr := timedTool.Close(shortCtx); closeErr == nil {
		t.Error("Close under an expired budget = nil, want a timeout error")
	}
	close(timedState.release)
	time.Sleep(30 * time.Millisecond)
	if got := timedState.terminalCount(); got != 0 {
		t.Errorf("abandoned round wrote %d settlements after Close returned", got)
	}
	finalCtx, finalCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer finalCancel()
	if err := timedTool.Close(finalCtx); err != nil {
		t.Errorf("final Close after round drain = %v", err)
	}
}

// TestSubagentPackageTreatsPromptAsLiteralAndPropagatesSettlementFailure pins literal prompt handling, round failure and settlement failure propagation.
func TestSubagentPackageTreatsPromptAsLiteralAndPropagatesSettlementFailure(t *testing.T) {
	parent := &Assembly{Definition: Definition{Name: "caller", Model: "model-caller", Tools: []string{"worker"}}}
	builder := w4Builder()

	func() {
		state := newW4DelegationState()
		tool, err := NewTool(ToolOptions{Parent: parent, Builder: builder, Delegation: &w4ResultDelegation{state: state}})
		if err != nil {
			t.Fatalf("construct tool: %v", err)
		}
		t.Cleanup(func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = tool.Close(closeCtx)
		})
		const relPrompt = "./w4-does-not-exist.md"
		relativeArgs, err := json.Marshal(map[string]any{
			"name": "worker", "model": "model-worker", "prompt": relPrompt, "input": "start",
		})
		if err != nil {
			t.Fatalf("encode relative arguments: %v", err)
		}
		out, err := tool.Call(c8FrameContext("call-w4-relative-literal-prompt"), relativeArgs)
		if err != nil {
			t.Fatalf("call_subagent with relative literal prompt returned protocol error: %v", err)
		}
		if receipt, ok := out.(task.AdmissionReceipt); !ok || !receipt.Accepted || receipt.Kind != task.AdmissionFresh {
			t.Fatalf("relative literal prompt answered %#v, want a fresh admission receipt", out)
		}
		c8Wait(t, func() bool { return state.terminalCount() >= 1 }, "relative literal prompt settlement")
		if got := state.roundAt(0).Instruction; got != relPrompt {
			t.Fatalf("relative prompt instruction = %q, want literal %q", got, relPrompt)
		}
		secretPath := filepath.Join(t.TempDir(), "secret_prompt.md")
		if err := os.WriteFile(secretPath, []byte("DO_NOT_READ_FROM_DISK"), 0o644); err != nil {
			t.Fatalf("write secret prompt file: %v", err)
		}
		args, err := json.Marshal(map[string]any{
			"name": "worker", "model": "model-worker", "prompt": secretPath, "input": "start",
		})
		if err != nil {
			t.Fatalf("encode arguments: %v", err)
		}
		out, err = tool.Call(c8FrameContext("call-w4-abs-literal-prompt"), args)
		if err != nil {
			t.Fatalf("call_subagent with path-shaped literal prompt returned protocol error: %v", err)
		}
		receipt, ok := out.(task.AdmissionReceipt)
		if !ok || !receipt.Accepted || receipt.Kind != task.AdmissionFresh {
			t.Fatalf("path-shaped literal prompt answered %#v, want a fresh admission receipt", out)
		}
		c8Wait(t, func() bool { return state.terminalCount() >= 2 }, "path-shaped literal prompt settlement")
		if got := state.roundAt(1).Instruction; got != secretPath || strings.Contains(got, "DO_NOT_READ_FROM_DISK") {
			t.Fatalf("path-shaped prompt instruction = %q, want literal path without disk content", got)
		}
		if got := state.terminalAt(1); got != task.StatusSettled {
			t.Errorf("literal prompt terminal = %v, want settled", got)
		}
		if got := state.bodyAt(1); got != "w4-settled" {
			t.Errorf("literal prompt body = %q, want the round result", got)
		}
		if got := state.admissionCount(); got != 2 {
			t.Errorf("literal prompt admissions = %d, want 2", got)
		}
	}()

	func() {
		state := newW4DelegationState()
		state.setSubmit(agent.DelegatedAnswer{Status: task.StatusFailed, Failure: "w4 round failure cause"}, nil)
		tool, err := NewTool(ToolOptions{Parent: parent, Builder: builder, Delegation: &w4ResultDelegation{state: state}})
		if err != nil {
			t.Fatalf("construct failed-round tool: %v", err)
		}
		t.Cleanup(func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = tool.Close(closeCtx)
		})
		out, err := tool.Call(c8FrameContext("call-w4-round-fail"), []byte(`{"name":"worker","model":"model-worker","prompt":"work","input":"start"}`))
		if err != nil {
			t.Fatalf("call failed-round tool: %v", err)
		}
		if _, ok := out.(task.AdmissionReceipt); !ok {
			t.Fatalf("failed-round call answered %#v, want an admission receipt", out)
		}
		c8Wait(t, func() bool { return state.terminalCount() >= 1 }, "failed round settlement")
		if got := state.terminalAt(0); got != task.StatusFailed {
			t.Errorf("failed round terminal = %v, want failed", got)
		}
		if got := state.bodyAt(0); !strings.Contains(got, "w4 round failure cause") {
			t.Errorf("failed round body = %q, want the failure cause", got)
		}
	}()

	func() {
		state := newW4DelegationState()
		state.setSubmit(agent.DelegatedAnswer{}, errors.New("w4 pipeline boom"))
		tool, err := NewTool(ToolOptions{Parent: parent, Builder: builder, Delegation: &w4ResultDelegation{state: state}})
		if err != nil {
			t.Fatalf("construct pipeline-error tool: %v", err)
		}
		t.Cleanup(func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = tool.Close(closeCtx)
		})
		if _, err := tool.Call(c8FrameContext("call-w4-pipeline-fail"), []byte(`{"name":"worker","model":"model-worker","prompt":"work","input":"start"}`)); err != nil {
			t.Fatalf("call pipeline-error tool: %v", err)
		}
		c8Wait(t, func() bool { return state.terminalCount() >= 1 }, "pipeline error settlement")
		if got := state.terminalAt(0); got != task.StatusFailed {
			t.Errorf("pipeline error terminal = %v, want failed", got)
		}
		if got := state.bodyAt(0); !strings.Contains(got, "w4 pipeline boom") {
			t.Errorf("pipeline error body = %q, want the pipeline cause", got)
		}
	}()

	func() {
		settleErr := errors.New("w4 result settlement refused")
		state := newW4DelegationState()
		state.setSettleErr(settleErr)
		var hookMu sync.Mutex
		var observed []settlementFailure
		tool, err := NewTool(ToolOptions{
			Parent:     parent,
			Builder:    builder,
			Delegation: &w4ResultDelegation{state: state},
			OnSettlementError: func(taskID event.TaskID, err error) {
				hookMu.Lock()
				observed = append(observed, settlementFailure{taskID: taskID, err: err})
				hookMu.Unlock()
			},
		})
		if err != nil {
			t.Fatalf("construct settlement-failure tool: %v", err)
		}
		out, err := tool.Call(c8FrameContext("call-w4-settle-fail"), []byte(`{"name":"worker","model":"model-worker","prompt":"work","input":"start"}`))
		if err != nil {
			t.Fatalf("call settlement-failure tool: %v", err)
		}
		receipt, ok := out.(task.AdmissionReceipt)
		if !ok || !receipt.Accepted {
			t.Fatalf("settlement-failure call answered %#v, want an admission receipt", out)
		}
		c8Wait(t, func() bool {
			hookMu.Lock()
			defer hookMu.Unlock()
			return len(observed) >= 1
		}, "observed settlement failure")
		hookMu.Lock()
		gotObserved := append([]settlementFailure(nil), observed...)
		hookMu.Unlock()
		if len(gotObserved) != 1 || gotObserved[0].taskID != receipt.TaskID || !errors.Is(gotObserved[0].err, settleErr) {
			t.Errorf("observed settlement failures = %+v, want task %s beside %v", gotObserved, receipt.TaskID, settleErr)
		}
		if got := state.terminalAt(0); got != task.StatusSettled {
			t.Errorf("settlement attempt terminal = %v, want settled", got)
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if closeErr := tool.Close(closeCtx); !errors.Is(closeErr, settleErr) {
			t.Errorf("Close error = %v, want it to carry %v", closeErr, settleErr)
		}
	}()

	func() {
		settleErr := errors.New("w4 plain settlement refused")
		state := newW4DelegationState()
		state.setSettleErr(settleErr)
		var hookMu sync.Mutex
		var observed []settlementFailure
		tool, err := NewTool(ToolOptions{
			Parent:     parent,
			Builder:    builder,
			Delegation: &w4PlainDelegation{state: state},
			OnSettlementError: func(taskID event.TaskID, err error) {
				hookMu.Lock()
				observed = append(observed, settlementFailure{taskID: taskID, err: err})
				hookMu.Unlock()
			},
		})
		if err != nil {
			t.Fatalf("construct plain settlement-failure tool: %v", err)
		}
		out, err := tool.Call(c8FrameContext("call-w4-plain-settle-fail"), []byte(`{"name":"worker","model":"model-worker","prompt":"work","input":"start"}`))
		if err != nil {
			t.Fatalf("call plain settlement-failure tool: %v", err)
		}
		receipt, ok := out.(task.AdmissionReceipt)
		if !ok || !receipt.Accepted {
			t.Fatalf("plain settlement-failure call answered %#v, want an admission receipt", out)
		}
		c8Wait(t, func() bool {
			hookMu.Lock()
			defer hookMu.Unlock()
			return len(observed) >= 1
		}, "observed plain settlement failure")
		hookMu.Lock()
		gotObserved := append([]settlementFailure(nil), observed...)
		hookMu.Unlock()
		if len(gotObserved) != 1 || gotObserved[0].taskID != receipt.TaskID || !errors.Is(gotObserved[0].err, settleErr) {
			t.Errorf("observed plain settlement failures = %+v, want task %s beside %v", gotObserved, receipt.TaskID, settleErr)
		}
		if got := state.terminalAt(0); got != task.StatusSettled {
			t.Errorf("plain settlement attempt terminal = %v, want settled", got)
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if closeErr := tool.Close(closeCtx); !errors.Is(closeErr, settleErr) {
			t.Errorf("plain Close error = %v, want it to carry %v", closeErr, settleErr)
		}
	}()
}

// settleFenceDelegation models a delegation ledger whose settlement write blocks
// on its context so tests can verify immediate cancellation on Close timeout.
type settleFenceDelegation struct {
	mu              sync.Mutex
	next            int
	submitBlock     bool
	settleBlock     bool
	settleDelay     time.Duration
	closeReturned   *atomic.Bool
	enteredSettle   chan struct{}
	enteredOnce     sync.Once
	cancelledSettle chan struct{}
	cancelledOnce   sync.Once
	driftedWrites   atomic.Int64
	cancelledWrites atomic.Int64
	committedWrites atomic.Int64
}

// Delegate admits one fresh task for the call.
func (d *settleFenceDelegation) Delegate(_ context.Context, req agent.Delegation) (task.AdmissionReceipt, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.next++
	return task.AdmissionReceipt{
		CallID:   req.CallID,
		TaskID:   event.TaskID(fmt.Sprintf("fence-task-%d", d.next)),
		Accepted: true,
		Kind:     task.AdmissionFresh,
	}, nil
}

// Complete forwards one settlement write through CompleteWithResult.
func (d *settleFenceDelegation) Complete(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID) (task.Notice, error) {
	return d.CompleteWithResult(ctx, taskID, status, fact, "")
}

// CompleteWithResult blocks until settlement cancellation or commit, recording any
// write whose context remained live after Close returned.
func (d *settleFenceDelegation) CompleteWithResult(ctx context.Context, _ event.TaskID, _ task.Status, _ event.EventID, _ string) (task.Notice, error) {
	d.enteredOnce.Do(func() {
		if d.enteredSettle != nil {
			close(d.enteredSettle)
		}
	})
	if d.settleBlock {
		select {
		case <-ctx.Done():
			d.cancelledWrites.Add(1)
			d.cancelledOnce.Do(func() {
				if d.cancelledSettle != nil {
					close(d.cancelledSettle)
				}
			})
			return task.Notice{}, ctx.Err()
		case <-time.After(500 * time.Millisecond):
			d.driftedWrites.Add(1)
			return task.Notice{}, nil
		}
	}
	if d.settleDelay > 0 {
		timer := time.NewTimer(d.settleDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			d.cancelledWrites.Add(1)
			return task.Notice{}, ctx.Err()
		case <-timer.C:
		}
	}
	if ctx.Err() != nil {
		d.cancelledWrites.Add(1)
		return task.Notice{}, ctx.Err()
	}
	if d.closeReturned != nil && d.closeReturned.Load() {
		d.driftedWrites.Add(1)
	}
	d.committedWrites.Add(1)
	return task.Notice{}, nil
}

// Submit answers immediately or waits for cancellation before returning into settlement.
func (d *settleFenceDelegation) Submit(ctx context.Context, _ agent.DelegatedInput) (agent.DelegatedAnswer, error) {
	if d.submitBlock {
		<-ctx.Done()
		return agent.DelegatedAnswer{Status: task.StatusCancelled}, nil
	}
	return agent.DelegatedAnswer{Status: task.StatusSettled, Body: "done"}, nil
}

// TestCloseTimeoutCancelsInFlightSettlement verifies that a timed-out Close synchronously cancels in-flight settlements without post-close drift writes.
func TestCloseTimeoutCancelsInFlightSettlement(t *testing.T) {
	parent := &Assembly{Definition: Definition{Name: "caller", Model: "model-caller", Tools: []string{"worker"}}}
	builder := w4Builder()
	callArgs := []byte(`{"name":"worker","model":"model-worker","prompt":"work","input":"start"}`)

	t.Run("in-flight settlement cancels immediately on Close timeout", func(t *testing.T) {
		var observedErrors atomic.Int64
		stub := &settleFenceDelegation{
			settleBlock:     true,
			enteredSettle:   make(chan struct{}),
			cancelledSettle: make(chan struct{}),
		}
		tool, err := NewTool(ToolOptions{
			Parent:     parent,
			Builder:    builder,
			Delegation: stub,
			OnSettlementError: func(event.TaskID, error) {
				observedErrors.Add(1)
			},
		})
		if err != nil {
			t.Fatalf("construct tool: %v", err)
		}
		out, err := tool.Call(c8FrameContext("call-fence-inflight"), callArgs)
		if err != nil {
			t.Fatalf("call tool: %v", err)
		}
		if receipt, ok := out.(task.AdmissionReceipt); !ok || !receipt.Accepted {
			t.Fatalf("call answered %#v, want accepted receipt", out)
		}
		select {
		case <-stub.enteredSettle:
		case <-time.After(2 * time.Second):
			t.Fatal("serve goroutine never reached CompleteWithResult")
		}
		shortCtx, shortCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer shortCancel()
		if closeErr := tool.Close(shortCtx); closeErr == nil {
			t.Fatal("Close under expired budget = nil, want timeout error")
		}
		select {
		case <-stub.cancelledSettle:
		case <-time.After(200 * time.Millisecond):
			t.Fatal("in-flight settlement context was not cancelled after Close timeout")
		}
		if got := stub.driftedWrites.Load(); got != 0 {
			t.Fatalf("drifted settlement writes = %d, want 0", got)
		}
		if got := stub.cancelledWrites.Load(); got != 1 {
			t.Fatalf("cancelled settlement writes = %d, want 1", got)
		}
		finalCtx, finalCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer finalCancel()
		if err := tool.Close(finalCtx); err != nil {
			t.Fatalf("final Close after cancelled settlement = %v, want nil", err)
		}
		if got := observedErrors.Load(); got != 0 {
			t.Fatalf("OnSettlementError count = %d, want 0 for close-timeout cancellation", got)
		}
	})

	t.Run("concurrent rounds racing Close timeout never drift-write after Close returns", func(t *testing.T) {
		const rounds = 16
		var closeReturned atomic.Bool
		stub := &settleFenceDelegation{
			submitBlock:   true,
			settleDelay:   40 * time.Millisecond,
			closeReturned: &closeReturned,
		}
		tool, err := NewTool(ToolOptions{
			Parent:     parent,
			Builder:    builder,
			Delegation: stub,
		})
		if err != nil {
			t.Fatalf("construct racing tool: %v", err)
		}
		for i := range rounds {
			out, callErr := tool.Call(c8FrameContext(fmt.Sprintf("call-fence-race-%d", i)), callArgs)
			if callErr != nil {
				t.Fatalf("call %d: %v", i, callErr)
			}
			if receipt, ok := out.(task.AdmissionReceipt); !ok || !receipt.Accepted {
				t.Fatalf("call %d answered %#v, want accepted receipt", i, out)
			}
		}
		shortCtx, shortCancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer shortCancel()
		closeErr := tool.Close(shortCtx)
		closeReturned.Store(true)
		if closeErr == nil {
			t.Fatal("racing Close under expired budget = nil, want timeout error")
		}
		finalCtx, finalCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer finalCancel()
		if err := tool.Close(finalCtx); err != nil {
			t.Fatalf("final Close after racing rounds drained = %v, want nil", err)
		}
		if got := stub.driftedWrites.Load(); got != 0 {
			t.Fatalf("drifted settlement writes after Close returned = %d, want 0", got)
		}
	})
}
