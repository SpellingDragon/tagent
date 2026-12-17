package assembly

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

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

const (
	reasonSwitchClosed = "the diagnostic switch of this subsystem is off"
	reasonFaceOpen     = "the switch opened the face over its wired subsystem"
	reasonNoAnchors    = "the run carries no reflection anchor store"
	reasonNoRecorder   = "the run carries no training recorder"
	reasonNoObserver   = "the run carries no observation face"
)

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

// DiagnosticFace reports the state of one optional diagnostic face.
type DiagnosticFace struct {
	// Subsystem names the face this reading belongs to.
	Subsystem DiagnosticSubsystem
	// Open reports whether the switch opened a wired face.
	Open bool
	// Available reports whether the subsystem behind the face is wired.
	Available bool
	// Reason names the state of the face.
	Reason string
}

// DiagnosticWatermark is the reflection watermark reading.
type DiagnosticWatermark struct {
	// Wired reports whether the assembly carries a reflection watermark store.
	Wired bool
	// Established reports whether the watermark was read.
	Established bool
	// Moment is the watermark; zero marks no consumed turn yet.
	Moment time.Time
	// Reason names an unestablished watermark.
	Reason string
}

// DiagnosticReflection is the reflection and self-evolution reading.
type DiagnosticReflection struct {
	// Face is the switch and wiring reading of this subsystem.
	Face DiagnosticFace
	// Watermark is the reflection watermark reading.
	Watermark DiagnosticWatermark
}

// DiagnosticRecordingLoss is one training record the production points could
// not write.
type DiagnosticRecordingLoss struct {
	// Kind names the record kind.
	Kind string
	// ID is the identity of the record.
	ID string
	// Reason is the named failure that stopped the write.
	Reason string
}

// DiagnosticTraining is the training record reading.
type DiagnosticTraining struct {
	// Face is the switch and wiring reading of this subsystem.
	Face DiagnosticFace
	// Recorder reports whether the assembly carries a training recorder.
	Recorder bool
	// Snapshots counts the request snapshots the run holds.
	Snapshots int
	// Losses lists the records the production points could not write.
	Losses []DiagnosticRecordingLoss
}

// DiagnosticTelemetry is the post-commit observation reading.
type DiagnosticTelemetry struct {
	// Face is the switch and wiring reading of this subsystem.
	Face DiagnosticFace
	// Observer reports whether the assembly carries an observation face.
	Observer bool
	// Presentations counts the After pass presentations the run took.
	Presentations int
	// Views counts the rendered views.
	Views int
	// Gaps counts the visible observation gaps.
	Gaps int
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
	// Reflection is the reflection and self-evolution reading.
	Reflection DiagnosticReflection
	// Training is the training record reading.
	Training DiagnosticTraining
	// Telemetry is the post-commit observation reading.
	Telemetry DiagnosticTelemetry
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
	report := DiagnosticReport{
		Instance:   r.instance,
		Switches:   switches,
		Query:      snapshot,
		Reflection: r.reflectionFace(switches.Reflection),
		Training:   r.trainingFace(switches.Training),
		Telemetry:  r.telemetryFace(switches.Telemetry),
		Lifecycle:  r.lifecycleFace(),
	}
	return report, nil
}

// reflectionFace reports the reflection watermark wiring of the run.
func (r *Run) reflectionFace(open bool) DiagnosticReflection {
	return DiagnosticReflection{
		Face:      diagnosticFace(SubsystemReflection, open, false, reasonNoAnchors),
		Watermark: DiagnosticWatermark{Reason: reasonNoAnchors},
	}
}

// trainingFace reports the training record wiring of the run.
func (r *Run) trainingFace(open bool) DiagnosticTraining {
	wired := r.capture != nil
	reading := DiagnosticTraining{
		Face:     diagnosticFace(SubsystemTraining, open, wired, reasonNoRecorder),
		Recorder: wired,
		Losses:   []DiagnosticRecordingLoss{},
	}
	if wired {
		reading.Snapshots = len(r.capture.Snapshots())
	}
	if r.loop != nil {
		for _, loss := range r.loop.RecordingLosses() {
			reason := ""
			if loss.Err != nil {
				reason = loss.Err.Error()
			}
			reading.Losses = append(reading.Losses, DiagnosticRecordingLoss{Kind: loss.Kind, ID: loss.ID, Reason: reason})
		}
	}
	return reading
}

// telemetryFace reports the observation face of the run.
func (r *Run) telemetryFace(open bool) DiagnosticTelemetry {
	return DiagnosticTelemetry{
		Face:     diagnosticFace(SubsystemTelemetry, open, r.observers, reasonNoObserver),
		Observer: r.observers,
	}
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

// diagnosticFace reports one optional face: an unwired subsystem stays closed.
func diagnosticFace(subsystem DiagnosticSubsystem, open, available bool, missing string) DiagnosticFace {
	face := DiagnosticFace{Subsystem: subsystem, Open: open && available, Available: available}
	switch {
	case !available:
		face.Reason = missing
	case !open:
		face.Reason = reasonSwitchClosed
	default:
		face.Reason = reasonFaceOpen
	}
	return face
}
