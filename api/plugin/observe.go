// 契约: docs/wiki/plugin/plugin-architecture.md#overview
package plugin

import (
	"context"

	"github.com/SpellingDragon/tagent/api/event"
)

// FactLookup reads one committed fact by identity: the read-only face the
// post-commit wiring resolves an already committed fact through. It answers
// with the fact as committed and never with a reconstruction, so an identity
// that did not commit is refused rather than fabricated.
//
// The redline list (2 rules):
// MUST answer the fact as it committed, and report an identity with no committed fact as an error.
// MUST NOT fabricate a fact or answer a reconstruction.
type FactLookup interface {
	// CommittedFact returns the committed fact the identity names. An identity
	// with no committed fact behind it is an error, never an empty fact.
	CommittedFact(ctx context.Context, id event.EventID) (event.Event, error)
}

// Layer names one layer of the layered SDK observation attempted for one
// committed fact. The layers are attempted in the fixed order the constants
// declare, so one audit record always reads trace then metric regardless of
// how many facts one run observes.
type Layer string

const (
	// LayerTrace is the trace layer: the span the SDK records for one
	// committed fact.
	LayerTrace Layer = "trace"

	// LayerMetric is the metric layer: the counter the SDK adds for one
	// committed fact.
	LayerMetric Layer = "metric"
)

// Attempt is one SDK observation attempt at one layer: the layer it was made
// at and whether it was skipped because the observation is switched off. A
// skipped attempt is a legitimate recorded state, not a silent omission: an
// audit reader sees which layers the SDK attempted and which it deliberately
// left alone.
//
// An attempt here is an observation attempt at one SDK layer, never a model
// attempt: the remembered form of a model attempt is a record of the training
// surface, and the identity of a model attempt is the event package's
// AttemptID. The three readings stay apart and none is decoded as another.
type Attempt struct {
	// Layer names the layer the attempt was made at.
	Layer Layer

	// Skipped reports the attempt was not made because the observation is
	// switched off. A layer that ran records the attempt as made, whether or
	// not the framework behind it holds a real exporter yet.
	Skipped bool
}

// AuditRecord is the layered audit record of one committed fact's observation:
// one entry per SDK layer, in the fixed layer order, describing the attempt
// that layer made for that fact. The record is evidence about the observation,
// never about the fact: it carries the fact's identity and the layered
// attempts and rewrites nothing the fact already holds.
type AuditRecord struct {
	// Fact is the identity of the committed fact the attempts were made for.
	Fact event.EventID

	// Attempts holds one entry per SDK layer, in the fixed layer order
	// trace then metric.
	Attempts []Attempt
}

// AuditSink is the audit side of the observation bypass: it receives the
// layered audit record of one observed fact and reports whether the record
// landed. An implementation must be safe for concurrent use, because the
// post-commit pass may observe facts from several writers at once.
//
// The redline list (3 rules):
// MUST be safe for concurrent use.
// MUST report a record that did not land as a missing observation.
// MUST NOT touch the committed fact the record describes.
type AuditSink interface {
	// Audit hands one layered audit record to the audit side. A returned
	// error means the record did not land and is reported to the caller as a
	// missing observation; it never touches the committed fact the record
	// describes.
	Audit(ctx context.Context, record AuditRecord) error
}
