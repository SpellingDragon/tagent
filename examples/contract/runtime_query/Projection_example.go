package runtimequeryexample

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/query"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// singleLedgerReading implements query.Reading over configured agents, tracked
// session sites and single-ledger tasks.
type singleLedgerReading struct {
	agents []event.AgentID
	sites  []query.SiteReading
	tasks  []query.TaskReading
}

// Agents reports the configured agent identities.
func (r singleLedgerReading) Agents(context.Context) ([]event.AgentID, error) {
	return append([]event.AgentID(nil), r.agents...), nil
}

// Sites reports the tracked session sites.
func (r singleLedgerReading) Sites(context.Context) ([]query.SiteReading, error) {
	return append([]query.SiteReading(nil), r.sites...), nil
}

// Tasks reports the single-ledger task readings held by the task owner.
func (r singleLedgerReading) Tasks(context.Context) ([]query.TaskReading, error) {
	return append([]query.TaskReading(nil), r.tasks...), nil
}

var _ query.Reading = singleLedgerReading{}

// ExampleProjection reads one bounded snapshot over the runtime inventory.
func ExampleProjection(ctx context.Context, reads query.Reading, filter query.ListFilter) (query.Snapshot, error) {
	projection := query.NewProjection(query.NewInventory(reads), 8)
	snapshot, _, err := projection.Snapshot(ctx, filter)
	return snapshot, err
}

// ExampleSingleLedgerProjection builds a bounded Projection over a
// single-ledger Reading and returns an authorized read-only Snapshot.
func ExampleSingleLedgerProjection(ctx context.Context) (query.Snapshot, error) {
	source := event.Address{AgentID: "assistant", SessionID: "session-1"}
	reads := singleLedgerReading{
		agents: []event.AgentID{"assistant"},
		sites: []query.SiteReading{
			{Address: source, Instance: "instance-1"},
		},
		tasks: []query.TaskReading{
			{
				TaskID:      "task-1",
				Spec:        task.Spec{TaskID: "task-1", CallID: "call-1", Source: source},
				Status:      task.StatusSettled,
				Consumed:    true,
				ResultEvent: "event-result-1",
			},
		},
	}
	filter := query.ListFilter{
		Scope: query.AuthorizationScope{
			Agents:   []event.AgentID{"assistant"},
			Sessions: []event.Address{source},
		},
	}
	return ExampleProjection(ctx, reads, filter)
}
