package assembly

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/query"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// DiagnosticSubsystem names one diagnostic face of the host.
type DiagnosticSubsystem string

// SubsystemReflection names the reflection face; the sibling constants name the other diagnostic faces.
const (
	// SubsystemReflection names the reflection and self-evolution face.
	SubsystemReflection DiagnosticSubsystem = "reflection"
	// SubsystemTraining names the training record face.
	SubsystemTraining DiagnosticSubsystem = "training"
	// SubsystemTelemetry names the post-commit observation face.
	SubsystemTelemetry DiagnosticSubsystem = "telemetry"
)

// DiagnosticSwitchEnv names the environment variable the host reads the
// diagnostic switches from.
const DiagnosticSwitchEnv = "TAGENT_DIAGNOSTICS"

// ErrDiagnosticSwitchUnknown reports a diagnostic switch naming no subsystem.
var ErrDiagnosticSwitchUnknown = errors.New("tagent: the diagnostic switch names no subsystem of this host")

// DiagnosticSwitches names the diagnostic faces the host was started with.
type DiagnosticSwitches struct {
	// Reflection opens the reflection and self-evolution face.
	Reflection bool
	// Training opens the training record face.
	Training bool
	// Telemetry opens the post-commit observation face.
	Telemetry bool
}

// DiagnosticSwitchesFromEnv reads the diagnostic switches from the environment.
func DiagnosticSwitchesFromEnv() (DiagnosticSwitches, error) {
	var switches DiagnosticSwitches
	for _, token := range strings.Split(os.Getenv(DiagnosticSwitchEnv), ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		switch DiagnosticSubsystem(strings.ToLower(token)) {
		case SubsystemReflection:
			switches.Reflection = true
		case SubsystemTraining:
			switches.Training = true
		case SubsystemTelemetry:
			switches.Telemetry = true
		default:
			return DiagnosticSwitches{}, fmt.Errorf("%w: %q", ErrDiagnosticSwitchUnknown, token)
		}
	}
	return switches, nil
}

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
	// Switches are the diagnostic switches the reading was taken with.
	Switches DiagnosticSwitches
	// Query is the unified runtime map.
	Query query.Snapshot
	// Modules holds read-only diagnostics reported by mounted plugin flows.
	Modules map[string]any
	// Lifecycle is the host lifecycle reading.
	Lifecycle DiagnosticLifecycle
}

// Diagnostics reads every diagnostic face of this run under the caller's
// authorization scope.
func (r *Run) Diagnostics(ctx context.Context, filter query.ListFilter, switches DiagnosticSwitches) (DiagnosticReport, error) {
	snapshot, err := r.Query(ctx, filter)
	if err != nil {
		return DiagnosticReport{}, err
	}
	modules, err := r.moduleDiagnostics(ctx)
	if err != nil {
		return DiagnosticReport{}, err
	}
	report := DiagnosticReport{
		Instance:  r.instance,
		Switches:  switches,
		Query:     snapshot,
		Modules:   modules,
		Lifecycle: r.lifecycleFace(),
	}
	return report, nil
}

// moduleDiagnostics aggregates read-only diagnostics from the run-level and
// per-agent flows in declaration order.
func (r *Run) moduleDiagnostics(ctx context.Context) (map[string]any, error) {
	out := map[string]any{}
	if r == nil {
		return out, nil
	}
	if r.runFlow != nil {
		readings, err := r.runFlow.Diagnostics(ctx)
		if err != nil {
			return nil, err
		}
		for name, reading := range readings {
			out[name] = reading
		}
	}
	var ids []event.AgentID
	if r.decl != nil {
		ids = agentIDsInOrder(r.decl.Agents)
	} else {
		for id := range r.agentFlows {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	}
	for _, id := range ids {
		flow := r.agentFlows[id]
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

// lifecycleFace reports whether the run is closing and the open delegations.
func (r *Run) lifecycleFace() DiagnosticLifecycle {
	reading := DiagnosticLifecycle{
		Closing:   r.isClosing(),
		Recovered: []DiagnosticRecovery{},
	}
	if r.delegator != nil {
		reading.Reconciliation = DiagnosticReconciliation{Wired: true, Booked: r.delegator.Pending()}
	}
	return reading
}
