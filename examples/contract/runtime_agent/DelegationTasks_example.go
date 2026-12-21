package agentexample

import (
	"context"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// ExampleDelegationTasks drives the single-ledger DelegationTasks contract
// through Admit, UnsettledTasks, Settle, PendingReflow and Consume on the
// originating session's fact store.
func ExampleDelegationTasks() {
	ctx := context.Background()
	store := durable.GuardFactStore(ledger.NewMemoryFactStore())
	committer := func(ctx context.Context, scope event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error) {
		sessionScope := durable.Session(scope)
		committed, err := store.AppendCommitted(ctx, sessionScope, durable.FactRecord{
			Header: durable.FactHeader{
				ID:      id,
				Scope:   sessionScope,
				Type:    factType,
				BodyLen: int64(len(body)),
			},
			Body: body,
		})
		if err != nil {
			return plugin.CommittedFact{}, err
		}
		header := committed[0].Header
		return plugin.CommittedFact{
			ID:            header.ID,
			Seq:           header.Seq,
			Timestamp:     header.Timestamp,
			Type:          header.Type,
			PayloadSHA256: header.PayloadSHA256,
			BodyLen:       header.BodyLen,
			Body:          body,
		}, nil
	}

	var tasks agent.DelegationTasks = agent.NewLedgerTasks(
		task.NewMemoryRegistry(),
		task.NewMemoryAdmission(),
		committer,
	)
	source := event.Address{AgentID: "assistant", SessionID: "session-1"}
	target := event.Address{AgentID: "worker", SessionID: "session-2"}
	receipt, err := tasks.Admit(ctx, task.Spec{
		CallID:       "call-1",
		DedupKey:     "instance-1/inv-1/decision-1/call-1",
		InvocationID: "inv-1",
		Source:       source,
		Target:       target,
	})
	if err != nil {
		return
	}
	unsettled := tasks.UnsettledTasks(source)
	if len(unsettled) != 1 {
		return
	}
	if err := tasks.Settle(ctx, source, receipt.TaskID, task.StatusSettled, "done", "event-result-1"); err != nil {
		return
	}
	pending := tasks.PendingReflow(source)
	if len(pending) != 1 {
		return
	}
	if err := tasks.Consume(ctx, source, receipt.TaskID, "event-consumed-1"); err != nil {
		return
	}
	if len(tasks.PendingReflow(source)) != 0 {
		return
	}
}
