package execution

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/assembly"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/task/approval"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// retiredLongContextChars is the ready input the cases below open on: 240,000
// bytes of message content, which the meter of a prompt reads as 60,000 tokens —
// past the 50,000 the retired threshold held responses at.
const retiredLongContextChars = 240_000

// retiredLongContextThreshold is the prompt size the retired fuse judged, kept
// as a fixture so the check states the threshold the anchor exercises.
const retiredLongContextThreshold = 50_000

// TestLongContextFuseRemoved pins that prompt length does not hold a response.
//
// - a 240,000-byte ready input answered with three calls dispatches every call, under the declared call cap and no length rule
// - no approval batch is registered for it and none is left pending: the size of the prompt is no ruling of its own
// - the same over-threshold response under a declared call cap of one is parked under that cap, so the check never passes vacuously
//
// 契约: docs/wiki/agent/execution-generations.md#turn-outcome
func TestLongContextFuseRemoved(t *testing.T) {
	t.Run("a long prompt admits every call", func(t *testing.T) {
		fuseLimits(t, agent.FuseLimits{CallCap: agent.DefaultResponseCallCap})
		book, dir := approvalBook(t, 0)
		run, provider, tool, addr := longPromptRig(t, "session-long-context-removed", 3)
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		if _, err := run.Invoke(ctx, assembly.InvokeRequest{
			InvocationID: "inv-long-context-removed",
			Address:      addr,
			Input:        longPromptInput(retiredLongContextChars),
		}); err != nil {
			t.Fatalf("invoke the long prompt range: %v", err)
		}
		if tokens := longPromptTokens(t, provider, 0); tokens <= retiredLongContextThreshold {
			t.Fatalf("the opening request carries %d prompt tokens, want it past the retired %d threshold the case is about",
				tokens, retiredLongContextThreshold)
		}
		if got := awaitToolCalls(t, tool, 3); got != 3 {
			t.Fatalf("dispatched calls of the over-threshold response = %d, want every call admitted: the prompt length is no ruling of its own", got)
		}
		if pending := book.Pending(); len(pending) != 0 {
			t.Fatalf("pending approvals of the over-threshold response = %d (%v), want none parked for its length", len(pending), pendingBatches(pending))
		}
		if registered := registeredBatches(t, dir); len(registered) != 0 {
			t.Fatalf("registered approval requests of the over-threshold response = %d (%v), want none", len(registered), registered)
		}
	})

	t.Run("a declared call cap still holds the same response", func(t *testing.T) {
		fuseLimits(t, agent.FuseLimits{CallCap: 1})
		book, dir := approvalBook(t, 0)
		run, _, tool, addr := longPromptRig(t, "session-long-context-capped", 3)
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		errs := invokeAsync(ctx, run, assembly.InvokeRequest{
			InvocationID: "inv-long-context-capped",
			Address:      addr,
			Input:        longPromptInput(retiredLongContextChars),
		})
		req := awaitBatchRequest(t, book, dir)
		if req.RuleID != "response-call-cap" {
			t.Fatalf("approval rule = %q, want the declared call cap: the prompt length must not stand beside it", req.RuleID)
		}
		if !strings.Contains(req.ArgsPreview, `"calls":3`) {
			t.Fatalf("approval preview = %q, want the three calls of the response the cap held", req.ArgsPreview)
		}
		decideBatch(t, book, req.ID, approval.ApprovalDenied)
		awaitAsync(t, errs)
		if got := tool.calls(); got != 0 {
			t.Fatalf("dispatched calls of a batch the cap refused = %d, want none", got)
		}
	})
}

// longPromptRig assembles the long-prompt runtime of one case: one agent and one
// tool, whose opening request is answered with the named number of calls.
func longPromptRig(t *testing.T, session string, calls int) (*assembly.Run, *convModel, *convTool, event.Address) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	tool := &convTool{name: "send", output: "sent"}
	provider := &convModel{name: "model-long-prompt", answer: func(req *model.Request) *model.Response {
		if len(req.Messages) == 1 {
			turn := make([]model.ToolCall, 0, calls)
			for at := 0; at < calls; at++ {
				turn = append(turn, convCall(fmt.Sprintf("call-long-%d", at), "send", fmt.Sprintf(`{"n":%d}`, at)))
			}
			return convToolTurn(turn...)
		}
		return convFinalTurn("done")
	}}
	decl := &config.Declaration{
		Entry:  "agent-a",
		Agents: []config.AgentSpec{{ID: "agent-a", Model: provider.name}},
	}
	run, err := assembly.Assemble(ctx, decl, map[event.AgentID]assembly.NativeAgent{
		"agent-a": {Model: provider, Tools: []trpctool.CallableTool{tool}},
	}, assembly.WithGovernance(passPolicy{}))
	if err != nil {
		t.Fatalf("assemble the long-prompt runtime: %v", err)
	}
	return run, provider, tool, event.Address{AgentID: "agent-a", SessionID: event.SessionID(session)}
}

// longPromptInput builds the ready input of the long-prompt cases: one user
// message carrying the named size of transcript material.
func longPromptInput(chars int) []model.Message {
	return []model.Message{{Role: model.RoleUser, Content: strings.Repeat("context ", chars/8)}}
}

// longPromptTokens approximates the prompt size of the named recorded request at
// the four-chars-per-token ratio, so the case reads the size it opened on
// without the run's own meter.
func longPromptTokens(t *testing.T, provider *convModel, at int) int {
	t.Helper()
	requests := provider.recorded()
	if len(requests) <= at {
		t.Fatalf("recorded requests = %d, want the round at index %d", len(requests), at)
	}
	bytes := 0
	for _, msg := range requests[at].Messages {
		bytes += len(msg.Content) + len(msg.ToolID) + len(msg.ToolName)
		for _, call := range msg.ToolCalls {
			bytes += len(call.ID) + len(call.Function.Name) + len(call.Function.Arguments)
		}
	}
	return bytes / 4
}

// pendingBatches renders the identities of the parked requests a case found.
func pendingBatches(pending []*approval.ApprovalRequest) []string {
	out := make([]string, 0, len(pending))
	for _, req := range pending {
		out = append(out, req.ID)
	}
	return out
}
