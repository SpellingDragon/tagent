// Package query is the runtime's read-only inspection projection: it carries the
// bounded, immutable view through which committed runtime state is listed and
// described across agents, sessions, invocations and tasks.
//
// The projection reads the facts the static binding, session site and task
// owners already hold, filters them by the scope the caller already has, and
// answers with immutable snapshots whose counts are derived from the detail
// entries rather than pre-aggregated.
package query

import (
	"errors"

	"github.com/SpellingDragon/tagent/api/event"
)

// AuthorizationScope is the set of objects a caller is already authorized to
// read. It is carried into a filter and is never widened by one: an empty scope
// reads nothing, and a dimension outside the scope is excluded rather than
// rewritten.
type AuthorizationScope struct {
	// Agents lists the agent identities the scope covers.
	Agents []event.AgentID
	// Sessions lists the session addresses the scope covers. A session is always
	// scoped to one agent, so it is named by its full address.
	Sessions []event.Address
}

// ListFilter is the one filter a list or detail request carries: the
// authorization scope the caller already holds together with the dimension
// filters that narrow the projection.
//
// The authorization scope is applied before every dimension filter, so an object
// the caller may not read is excluded rather than rewritten, and no dimensions
// are summed together. The agent dimensions in particular stay separate: a
// configured agent, a resident agent and a busy agent are three distinct readings
// taken from the detail entries, never one "running" number obtained by adding
// the three counts together.
type ListFilter struct {
	// Scope is the authorization scope the caller already holds.
	Scope AuthorizationScope
	// Agents narrows the projection to the named agent identities.
	Agents []event.AgentID
	// Sessions narrows the projection to the named session addresses.
	Sessions []event.Address
	// Kinds narrows the projection to the named object kinds.
	Kinds []ObjectKind
	// States narrows the projection to the named detail states. One named
	// state is a complete reading of one kind and keeps exactly the entries
	// that read the same.
	States []DetailState
}

// ObjectKind names the kind of object a reference or a detail entry describes.
type ObjectKind string

const (
	// ObjectAgent is an agent object.
	ObjectAgent ObjectKind = "agent"
	// ObjectSession is a session object.
	ObjectSession ObjectKind = "session"
	// ObjectInvocation is an invocation object.
	ObjectInvocation ObjectKind = "invocation"
	// ObjectTask is a task object.
	ObjectTask ObjectKind = "task"
)

// ObjectRef names one object of the projection without carrying its detail: the
// kind of object it is together with the identity that names it.
//
// Only the identity field matching Kind is populated, and that identity stays in
// the typed form its kind already defines, so no second, flattened identity
// vocabulary is introduced beside the event and task identifiers. Two references
// name one object by that identity, never by struct equality:
//   - two references name the same object when Kind and the identity fields of that kind match
//   - an agent is named by Address.AgentID, a session by Address and InstanceID
//   - an invocation is named by InvocationID, a task by TaskID
//   - every other field of a reference is content beside that identity and takes no part in equality
//   - two agent references that differ only in SessionID name one agent, not two
//   - compare references by that identity, never by struct equality or field by field: a key of the whole struct splits one object into several
//   - the stable identity order of a reading sorts by this identity, kinds first and then the identity fields of the kind (see DetailSource.Order)
type ObjectRef struct {
	// Kind names the kind of object the reference describes.
	Kind ObjectKind
	// Address is the explicit agent session the object belongs to.
	Address event.Address
	// InstanceID names the runtime instance the object belongs to, using the
	// instance identity the event vocabulary already defines.
	InstanceID event.InstanceID
	// InvocationID names an invocation object; it is empty for another kind.
	InvocationID event.InvocationID
	// TaskID names a task object; it is empty for another kind.
	TaskID event.TaskID
}

// Cursor is the opaque continuation token of one bounded, paged read.
//
// A cursor is minted together with the read that produced it and stays bound to
// that read's revision, authorization scope and filter. Presenting it under
// another authorization scope or under another filter is refused by name
// (ErrCursorScopeChanged, ErrCursorFilterChanged), replaying it at another
// revision is refused by name (ErrCursorRevisionMismatch), and presenting one
// whose bounded read window has expired is refused as ErrCursorWindowExpired.
// The token is opaque and cannot be constructed or inspected outside this
// package: it exposes no field, the zero value is not a usable cursor, and
// carrying a cursor never widens the scope it was minted under.
type Cursor struct {
	bound cursorBinding
}

// cursorBinding is the identity one cursor answers for: the revision, the
// authorization scope and the filter of the read that minted it. It is kept
// unexported so no caller can forge a cursor or read its binding.
type cursorBinding struct {
	// Revision is the snapshot revision the minting read was anchored to.
	Revision Revision
	// Scope is the authorization scope the minting read ran under.
	Scope AuthorizationScope
	// Filter is the dimension filter the minting read ran under.
	Filter ListFilter
}

// ErrCursorRevisionMismatch, ErrCursorScopeChanged, ErrCursorFilterChanged and
// ErrCursorWindowExpired are the named cursor refusals: a cursor that does not
// match the read it is presented with is refused by name and never answered
// with a wrong page.
var (
	// ErrCursorRevisionMismatch refuses a cursor replayed at another revision
	// than the one it was minted at.
	ErrCursorRevisionMismatch = errors.New("query: the cursor was minted at another revision")
	// ErrCursorScopeChanged refuses a cursor presented under another
	// authorization scope than the one it was minted under.
	ErrCursorScopeChanged = errors.New("query: the cursor was minted under another authorization scope")
	// ErrCursorFilterChanged refuses a cursor presented under another filter
	// than the one it was minted under.
	ErrCursorFilterChanged = errors.New("query: the cursor was minted under another filter")
	// ErrCursorWindowExpired refuses a cursor whose bounded read window has
	// expired.
	ErrCursorWindowExpired = errors.New("query: the cursor's read window has expired")
	// ErrSnapshotBudgetExceeded refuses a read whose demand is larger than the
	// single-snapshot object budget can hold faithfully.
	ErrSnapshotBudgetExceeded = errors.New("query: the request exceeds the single-snapshot budget")
)

// SourceName names one backend source the projection reads from. Sources are
// read side by side and never added together into one global position.
type SourceName string

// SourcePosition is one source's own position in its own stream. The value is
// opaque: it is source-private, it is never parsed, and two positions of
// different sources are never compared or subtracted to fabricate a global lag
// across backends.
type SourcePosition string

// WatermarkLagState names which of the three readings a source's lag carries:
// the source has caught up with the snapshot revision, it lags by a known
// amount, or it lags by an amount nobody has measured.
type WatermarkLagState string

const (
	// WatermarkCaughtUp names a source that has reached the snapshot revision,
	// so there is no lag to report.
	WatermarkCaughtUp WatermarkLagState = "caught-up"
	// WatermarkLagKnown names a source that lags the snapshot revision by a
	// measured amount, carried in Lag together with the unit and the origin of
	// the measurement.
	WatermarkLagKnown WatermarkLagState = "lag-known"
	// WatermarkLagUnknown names a source that lags the snapshot revision by an
	// amount nobody has measured.
	WatermarkLagUnknown WatermarkLagState = "lag-unknown"
)

// SourceLag is a measured lag of one source behind the snapshot revision.
type SourceLag struct {
	// Amount is the measured distance of the source behind the snapshot
	// revision.
	Amount uint64
	// Unit names the unit Amount is measured in.
	Unit string
	// Origin names the party that produced the measurement.
	Origin string
}

// SourceWatermark is one source's position in the projection beside what is
// known about how far that source lags the snapshot revision.
type SourceWatermark struct {
	// Source names the backend source this watermark is read from.
	Source SourceName
	// Position is the opaque position the source stands at.
	Position SourcePosition
	// LagState names which of the three readings the lag of this source
	// carries: caught up, lag known or lag unknown.
	LagState WatermarkLagState
	// Lag reports the measured lag and is meaningful only when LagState is
	// WatermarkLagKnown.
	Lag SourceLag
}

// Budget bounds what one snapshot read materializes: the largest number of
// snapshot objects and the largest number of estimated bytes of snapshot
// objects one read holds. A Budget with both bounds zero reads the complete
// view.
type Budget struct {
	// MaxObjects is the largest number of snapshot objects one read may
	// materialize; zero materializes without an object bound.
	MaxObjects int
	// MaxBytes is the largest number of estimated bytes the snapshot objects of
	// one read may hold; zero holds without a byte bound.
	MaxBytes int
}

// DefaultBudget is the budget a projection is built under when its caller names
// none.
var DefaultBudget = Budget{MaxObjects: 4096, MaxBytes: 4 << 20}

// SnapshotTruncation names the part of one filtered view the snapshot budget
// left out beside the view it did answer with. The zero value reports a
// complete view: every entry the filter keeps is held.
type SnapshotTruncation struct {
	// OmittedObjects counts the identities the reference dimensions of the
	// filter keep that the budget left out of the view, in the stable identity
	// order of the reading. With a state dimension active the count names the
	// candidates the reference dimensions keep.
	OmittedObjects int
}
