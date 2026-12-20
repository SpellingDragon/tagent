// Package durable states the single scoped fact storage contract every fact
// ledger writes through and reads back. One Scope names the range a fact
// belongs to — the framework range global consumers fold, or one complete
// (agent, session) range — one FactRecord carries the compact header beside its
// body bytes, and FactStore answers the six storage roles over that vocabulary:
// atomic batch append, identity point read, byte-range slice read, scope scan,
// active-to-history rotation and close. The package is a leaf over api/event and
// depends on the standard library alone.
package durable

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SpellingDragon/tagent/api/event"
)

// Scope names the range of facts one operation addresses: the session range of
// one complete address, or the framework range every global consumer folds. The
// zero Scope names no range at all, so a caller that forgot to name one is
// refused by validating it, never answered with a default range of its own.
type Scope struct {
	kind scopeKind
	addr event.Address
}

// scopeKind is the range a Scope names: none, one session, or the framework.
type scopeKind uint8

const (
	// scopeUnnamed is the zero Scope: no range is named.
	scopeUnnamed scopeKind = iota
	// scopeSession is the range of one complete (agent, session) address.
	scopeSession
	// scopeFramework is the range of the facts global consumers fold.
	scopeFramework
)

// Session names the range of one session: the facts its own recovery reads,
// written under the complete (agent, session) address that owns them.
func Session(addr event.Address) Scope {
	return Scope{kind: scopeSession, addr: addr}
}

// Framework names the framework range: the facts whose consumers fold them
// globally, held apart from every session's facts.
func Framework() Scope {
	return Scope{kind: scopeFramework}
}

// ErrInvalidScope reports a scope that names no range or an incomplete range.
// The more specific sentinels below wrap it, so errors.Is matches either one.
var ErrInvalidScope = errors.New("durable: invalid scope")

// ErrScopeMissing reports a write that names no range: the zero Scope reached a
// log, so the caller stated neither a session nor the framework range.
var ErrScopeMissing = fmt.Errorf("%w: the write names no scope", ErrInvalidScope)

// ErrScopeOwnerMismatch reports a fact whose stated scope and its original's
// owner disagree: a session scope names the owner's exact address, and a
// framework scope names no session at all.
var ErrScopeOwnerMismatch = fmt.Errorf("%w: the fact states another range than its owner names", ErrInvalidScope)

// ErrScopeIncomplete reports a session scope whose address names only an agent
// or only a session, so the range it states is not a session any read could
// address.
var ErrScopeIncomplete = fmt.Errorf("%w: the write names an incomplete session scope", ErrInvalidScope)

// ErrArchiveCorrupt reports stored bytes that contradict their frame or their
// stated checksum: a history file or active log whose frame cannot be trusted is
// named instead of being read as a fact or silently truncated.
var ErrArchiveCorrupt = errors.New("durable: the archive is corrupt")

// ErrConflict reports an append of one fact identity with different content:
// an identity already stored under other bytes is refused instead of overwritten.
var ErrConflict = errors.New("durable: the fact identity is already stored with different content")

// ErrRootWriteLocked reports a storage root already held by another writer: the
// exclusive directory lock admits one writer at a time.
var ErrRootWriteLocked = errors.New("durable: the storage root is locked by another writer")

// ErrJournalLegacyLayout reports a storage root holding the retired multi-key
// journal layout instead of the single-layer frame log layout.
var ErrJournalLegacyLayout = errors.New("durable: the storage root holds a retired journal layout")

// ErrClosed reports an operation on a store whose Close already returned.
var ErrClosed = errors.New("durable: the store is closed")

// ErrEventKeyRequired reports a record carrying no fact identity, or an
// identity operation called with an empty identity.
var ErrEventKeyRequired = errors.New("durable: a fact identity is required")

// ErrReadWithoutWriteRights reports a mutating operation on a store opened
// without write rights.
var ErrReadWithoutWriteRights = errors.New("durable: the store was opened without write rights")

// Validate answers nil for a scope an operation may use, and otherwise the
// named refusal of one that names no range or an incomplete session.
func (s Scope) Validate() error {
	switch s.kind {
	case scopeSession:
		if !s.addr.IsComplete() {
			return fmt.Errorf("%w: agent %q session %q", ErrScopeIncomplete, s.addr.AgentID, s.addr.SessionID)
		}
		return nil
	case scopeFramework:
		return nil
	default:
		return ErrScopeMissing
	}
}

// Matches answers nil when the original owner a fact carries belongs to the
// range the scope names, and otherwise the named mismatch.
func (s Scope) Matches(owner event.Address) error {
	if s.kind == scopeFramework {
		if owner.SessionID != "" {
			return fmt.Errorf("%w: framework scope, owner session %q", ErrScopeOwnerMismatch, owner.SessionID)
		}
		return nil
	}
	if s.addr != owner {
		return fmt.Errorf("%w: scope %s, owner %s/%s", ErrScopeOwnerMismatch, s, owner.AgentID, owner.SessionID)
	}
	return nil
}

// Address answers the session address a session scope names, and whether the
// scope names a session at all: the framework range and the zero Scope name
// none.
func (s Scope) Address() (event.Address, bool) {
	if s.kind != scopeSession {
		return event.Address{}, false
	}
	return s.addr, true
}

// IsFramework reports whether the scope names the framework range.
func (s Scope) IsFramework() bool { return s.kind == scopeFramework }

// IsZero reports whether the scope names no range, which is the state a write
// refuses as ErrScopeMissing.
func (s Scope) IsZero() bool { return s.kind == scopeUnnamed }

// String names the range as text, so a refusal or report states it.
func (s Scope) String() string {
	switch s.kind {
	case scopeSession:
		return fmt.Sprintf("session(%s/%s)", s.addr.AgentID, s.addr.SessionID)
	case scopeFramework:
		return "framework"
	default:
		return "no scope"
	}
}

// FactHeader is the compact metadata of one stored fact: identity, range,
// sequence, time, frozen type, body checksum and length, short summary,
// metadata, and the causal and correlation identities the fact carries. A scope
// scan filters on headers alone and reads a body only for the matched records.
type FactHeader struct {
	ID            event.EventID
	Scope         Scope
	Seq           int64
	Timestamp     time.Time
	Type          string
	PayloadSHA256 string
	BodyLen       int64
	Summary       string
	Meta          map[string]string
	CausationID   event.EventID
	CorrelationID string
}

// FactRecord is one stored fact: its compact header beside its body bytes. The
// identity point read answers the whole record and verifies PayloadSHA256
// against Body; a scan of headers leaves Body nil.
type FactRecord struct {
	Header FactHeader
	Body   []byte
}

// Validate answers nil for a record a store may append, and otherwise the named
// refusal of a missing identity or an invalid scope.
func (r FactRecord) Validate() error {
	if err := r.Header.Scope.Validate(); err != nil {
		return err
	}
	if r.Header.ID == "" {
		return ErrEventKeyRequired
	}
	if r.Header.BodyLen < 0 || int64(len(r.Body)) != r.Header.BodyLen {
		return fmt.Errorf("durable: record %q body length %d disagrees with header length %d",
			r.Header.ID, len(r.Body), r.Header.BodyLen)
	}
	return nil
}

// ScanQuery filters the stored facts of one Scope. An empty Types set matches
// every type, a zero Since or Until leaves that end open, Offset skips the first
// matching records, Limit caps the records answered (zero means no cap), and
// HeadersOnly answers records whose Body stays nil.
type ScanQuery struct {
	Scope       Scope
	Types       []string
	Since       time.Time
	Until       time.Time
	Offset      int
	Limit       int
	HeadersOnly bool
}

// Validate answers nil for a query a store may run, and otherwise the named
// refusal of a scope outside every range or a negative offset or limit.
func (q ScanQuery) Validate() error {
	if err := q.Scope.Validate(); err != nil {
		return err
	}
	if q.Offset < 0 {
		return fmt.Errorf("durable: scan offset %d is negative", q.Offset)
	}
	if q.Limit < 0 {
		return fmt.Errorf("durable: scan limit %d is negative", q.Limit)
	}
	return nil
}

// RotateResult reports what one active-to-history rotation moved beside what it
// kept: the records archived into history, the records remaining active and the
// byte sizes of both files after the barrier.
type RotateResult struct {
	Scope        Scope
	Archived     int
	Remaining    int
	ActiveBytes  int64
	HistoryBytes int64
}

// FactStore is the single scoped fact storage contract of the kernel: the six
// storage roles every ledger, search index and recovery path reads and writes
// through, all over the same Scope and FactRecord vocabulary.
//
//   - Append commits one batch atomically under the exclusive write lock; a repeated identity with identical content is idempotent and other content answers ErrConflict;
//   - Get reads one fact by identity and verifies its SHA-256, answering a corrupt frame as ErrArchiveCorrupt;
//   - ReadSlice reads one byte range of a stored body without decoding the whole body, naming the total length beside the slice;
//   - Scan filters the frame headers of one Scope, reading a body only for matched records and never touching sleeping sibling scopes;
//   - RotateToHistory moves the records below keepFromSeq to the history log behind a full-path fsync barrier;
//   - Close releases handles and the exclusive directory lock, idempotently; later reads and writes answer ErrClosed.
type FactStore interface {
	// Append commits the records atomically as one durable batch.
	Append(ctx context.Context, records ...FactRecord) error
	// Get reads one fact by identity within scope, verifying its checksum.
	Get(ctx context.Context, scope Scope, id event.EventID) (FactRecord, bool, error)
	// ReadSlice reads up to limit bytes starting at offset from the body of one
	// fact, naming the total body length and whether the fact exists.
	ReadSlice(ctx context.Context, scope Scope, id event.EventID, offset, limit int64) (body []byte, totalLen int64, ok bool, err error)
	// Scan answers the records of query.Scope matching the query filters.
	Scan(ctx context.Context, query ScanQuery) ([]FactRecord, error)
	// RotateToHistory moves records with Seq below keepFromSeq from the active
	// log into the history log and reports the counts and file sizes after the
	// fsync barrier.
	RotateToHistory(ctx context.Context, scope Scope, keepFromSeq int64) (RotateResult, error)
	// Close releases the store handles and the exclusive directory lock.
	Close() error
}

// CommittedFact pairs one committed record header with whether this call wrote a
// new frame rather than matching an already stored identity.
type CommittedFact struct {
	Header FactHeader
	Fresh  bool
}

// CommittedFactStore extends FactStore with an atomic append that answers the
// assigned headers and freshness flags of every input record in order.
type CommittedFactStore interface {
	FactStore
	AppendCommitted(ctx context.Context, records ...FactRecord) ([]CommittedFact, error)
}

// FactReader is the read-only capability of a FactStore, for consumers that
// read facts without the right to append or rotate.
type FactReader interface {
	Get(ctx context.Context, scope Scope, id event.EventID) (FactRecord, bool, error)
	ReadSlice(ctx context.Context, scope Scope, id event.EventID, offset, limit int64) (body []byte, totalLen int64, ok bool, err error)
	Scan(ctx context.Context, query ScanQuery) ([]FactRecord, error)
}

// FactWriter is the mutating capability of a FactStore, for callers that append
// and rotate facts without reading them back.
type FactWriter interface {
	Append(ctx context.Context, records ...FactRecord) error
	RotateToHistory(ctx context.Context, scope Scope, keepFromSeq int64) (RotateResult, error)
}

var (
	_ FactReader = FactStore(nil)
	_ FactWriter = FactStore(nil)
)
