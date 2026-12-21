package assembly

import (
	"context"
	"sort"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/query"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// DiagnosticRecovery is one restored task of the startup fold.
type DiagnosticRecovery struct {
	// TaskID is the task the durable chain covers.
	TaskID event.TaskID
	// Owner is the owner the admission material resolved against.
	Owner event.AgentID
	// Status is the status the chain folds to.
	Status task.Status
	// Recovered reports whether the task was rebuilt.
	Recovered bool
	// Refusal names why a chain rebuilt nothing.
	Refusal string
}

// DiagnosticReconciliation is the delegation ledger reading.
type DiagnosticReconciliation struct {
	// Wired reports whether the delegation ledger is attached.
	Wired bool
	// Booked counts the open delegations the ledger still holds.
	Booked int
}

// DiagnosticLifecycle is the host lifecycle reading.
type DiagnosticLifecycle struct {
	// Closing reports whether the close of this run has begun.
	Closing bool
	// Recovered lists the tasks the startup fold restored.
	Recovered []DiagnosticRecovery
	// Reconciliation is the delegation ledger reading.
	Reconciliation DiagnosticReconciliation
}

// DiagnosticReport is one diagnostic reading of the host.
type DiagnosticReport struct {
	// Instance is the identity of the assembled runtime.
	Instance event.InstanceID
	// Query is the unified runtime map.
	Query query.Snapshot
	// Modules holds read-only diagnostics reported by mounted plugin flows.
	Modules map[string]any
	// Lifecycle is the host lifecycle reading.
	Lifecycle DiagnosticLifecycle
}

// Diagnostics reads every diagnostic face of this run under the caller's authorization scope.
func (r *Run) Diagnostics(ctx context.Context, filter query.ListFilter) (DiagnosticReport, error) {
	snapshot, err := r.Query(ctx, filter)
	if err != nil {
		return DiagnosticReport{}, err
	}
	modules, err := r.moduleDiagnostics(ctx)
	if err != nil {
		return DiagnosticReport{}, err
	}
	return DiagnosticReport{
		Instance:  r.instance,
		Query:     snapshot,
		Modules:   modules,
		Lifecycle: r.lifecycleFace(),
	}, nil
}

// moduleDiagnostics aggregates read-only diagnostics from per-agent combined flows in declaration order.
func (r *Run) moduleDiagnostics(ctx context.Context) (map[string]any, error) {
	out := map[string]any{}
	if r == nil {
		return out, nil
	}
	var ids []event.AgentID
	if r.decl != nil {
		ids = agentIDsInOrder(r.decl.Agents)
	} else {
		for id := range r.combinedFlows {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	}
	for _, id := range ids {
		flow := r.combinedFlows[id]
		if flow == nil {
			continue
		}
		readings, err := flow.Diagnostics(ctx)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(readings))
		for name := range readings {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			key := name
			if _, exists := out[key]; exists {
				key = string(id) + ":" + name
			}
			out[key] = readings[name]
		}
	}
	return out, nil
}

// lifecycleFace reports whether the run is closing, recovered tasks and open delegations.
func (r *Run) lifecycleFace() DiagnosticLifecycle {
	r.mu.Lock()
	recovered := make([]DiagnosticRecovery, len(r.recoveredTasks))
	copy(recovered, r.recoveredTasks)
	closing := r.closing || r.closed
	r.mu.Unlock()
	reading := DiagnosticLifecycle{
		Closing:   closing,
		Recovered: recovered,
	}
	if r.delegator != nil {
		reading.Reconciliation = DiagnosticReconciliation{Wired: true, Booked: r.delegator.Pending()}
	}
	return reading
}
