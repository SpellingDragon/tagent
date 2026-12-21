package agentexample

import (
	"context"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// singleDecision is the canonical execution face: one model decision per drive,
// sub-delegation admitted as an asynchronous task on the originating session's
// ledger, and a bounded close that reports whether the drain reached
// termination.
type singleDecision struct{}

// Decide runs one model decision over the ready input of the invocation and
// reduces the model stream to its single terminal.
func (singleDecision) Decide(_ context.Context, inv agent.Invocation) (agent.Decision, error) {
	return agent.Decision{
		DecisionID:   event.DecisionID("decision-1"),
		InvocationID: inv.InvocationID,
		Terminal:     model.KindCompleted,
	}, nil
}

// Delegate admits one sub-agent call as an asynchronous task and reports its
// admission receipt, which states admission rather than a settled result.
func (singleDecision) Delegate(_ context.Context, req agent.Delegation) (task.AdmissionReceipt, error) {
	return task.AdmissionReceipt{
		CallID:   req.CallID,
		TaskID:   req.TaskID,
		Accepted: true,
		Kind:     task.AdmissionFresh,
	}, nil
}

// Close refuses new input, drains accepted work within the deadline and reports
// whether the drain reached real termination.
func (singleDecision) Close(context.Context, agent.CloseRequest) (agent.DrainReport, error) {
	return agent.DrainReport{Drained: true}, nil
}

var _ agent.Agent = singleDecision{}

// ExampleAgent drives one invocation through the three faces of its execution:
// the decision entry, the asynchronous delegation admission and the bounded
// close that ends it.
func ExampleAgent() {
	ctx := context.Background()
	face := singleDecision{}
	inv := agent.Invocation{
		InvocationID: "inv-1",
		Address:      event.Address{AgentID: "assistant", SessionID: "session-1"},
	}

	decision, err := face.Decide(ctx, inv)
	if err != nil {
		return
	}
	receipt, err := face.Delegate(ctx, agent.Delegation{
		InvocationID: inv.InvocationID,
		DecisionID:   decision.DecisionID,
		CallID:       "call-1",
		TaskID:       "task-1",
		Sites: agent.DelegationSites{
			Issuer: inv.Address,
			Target: event.Address{AgentID: "worker", SessionID: "session-2"},
		},
	})
	if err != nil {
		return
	}
	report, err := face.Close(ctx, agent.CloseRequest{Address: inv.Address, Timeout: time.Now().Add(30 * time.Second)})
	if err != nil {
		return
	}
	_ = decision.Terminal
	_ = receipt.Accepted
	_ = report.Drained
}
