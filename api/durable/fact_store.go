// Package durable states the single scoped fact storage contract every fact
// ledger writes through and reads back. One Scope names the range a fact
// belongs to — the framework range global consumers fold, or one complete
// (agent, session) range — one FactRecord carries the compact header beside its
// body bytes, and FactStore answers the seven storage roles over that
// vocabulary: committed batch append, identity point read, scope scan, scope
// enumeration, checkpoint save and load, and close. The package is a leaf over
// api/event and depends on the standard library alone.
package durable

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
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
// stated checksum: a fact record whose framing, scope, identity, or digest
// cannot be trusted is named instead of being accepted or silently truncated.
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

// Matches answers nil when the scope is valid and the original owner a fact
// carries belongs to the range the scope names, and otherwise the named scope
// refusal or mismatch.
func (s Scope) Matches(owner event.Address) error {
	if err := s.Validate(); err != nil {
		return err
	}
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

// Validate answers nil for a record a store may hold or append, and otherwise
// the named refusal of a missing identity, an invalid scope, a negative
// sequence, or a mismatched body length.
func (r FactRecord) Validate() error {
	if err := r.Header.Scope.Validate(); err != nil {
		return err
	}
	if r.Header.ID == "" {
		return ErrEventKeyRequired
	}
	if r.Header.Seq < 0 {
		return fmt.Errorf("durable: record %q sequence %d is negative", r.Header.ID, r.Header.Seq)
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

// CheckpointSnapshot pairs one derived checkpoint payload with the highest fact
// sequence number folded into it.
type CheckpointSnapshot struct {
	CutSeq  int64
	Payload []byte
}

// CommittedFact pairs one committed record header with whether this call wrote a
// new frame rather than matching an already stored identity.
type CommittedFact struct {
	Header FactHeader
	Fresh  bool
}

// FactStore is the single scoped fact storage contract of the kernel: seven
// storage roles sharing the same Scope and FactRecord vocabulary so facts and
// checkpoints can live behind one backend port.
//
//   - AppendCommitted commits one batch atomically within scope and returns the assigned headers and freshness flags in input order; a repeated identity with identical content is idempotent and other content answers ErrConflict;
//   - Get reads one fact by identity within scope and verifies its checksum, answering a corrupt record as ErrArchiveCorrupt;
//   - Scan filters the headers of one Scope in ascending Seq order, reading bodies only for matched records when HeadersOnly is false;
//   - ListScopes enumerates the scopes currently held by the store;
//   - SaveCheckpoint stores one derived checkpoint payload at cutSeq for scope;
//   - LoadCheckpoint reads the derived checkpoint snapshot for scope, reporting whether one exists;
//   - Close releases store handles idempotently; later operations answer ErrClosed.
type FactStore interface {
	// AppendCommitted commits records atomically within scope and returns the
	// committed header and freshness flag of each input record in order.
	AppendCommitted(ctx context.Context, scope Scope, records ...FactRecord) ([]CommittedFact, error)
	// Get reads one fact by identity within scope, verifying its checksum.
	Get(ctx context.Context, scope Scope, id event.EventID) (FactRecord, bool, error)
	// Scan answers the records of query.Scope matching the query filters.
	Scan(ctx context.Context, query ScanQuery) ([]FactRecord, error)
	// ListScopes enumerates the scopes currently stored.
	ListScopes(ctx context.Context) ([]Scope, error)
	// SaveCheckpoint persists the derived checkpoint payload at cutSeq for scope.
	SaveCheckpoint(ctx context.Context, scope Scope, cutSeq int64, payload []byte) error
	// LoadCheckpoint loads the derived checkpoint snapshot for scope.
	LoadCheckpoint(ctx context.Context, scope Scope) (CheckpointSnapshot, bool, error)
	// Close releases the store handles and locks.
	Close() error
}

// FactReader is the read-only capability of a FactStore, for consumers that
// read facts without mutating the store.
type FactReader interface {
	Get(ctx context.Context, scope Scope, id event.EventID) (FactRecord, bool, error)
	Scan(ctx context.Context, query ScanQuery) ([]FactRecord, error)
}

var _ FactReader = FactStore(nil)

var errNilFactStore = errors.New("durable: fact store is nil")

type guardedFactStore struct {
	inner FactStore
}

// GuardFactStore wraps inner with inbound record validation, SHA-256 digest
// binding, defensive copying, and outbound scope and integrity verification.
// Wrapping an already guarded store returns it unchanged.
func GuardFactStore(inner FactStore) FactStore {
	if inner == nil {
		return &guardedFactStore{}
	}
	if guarded, ok := inner.(*guardedFactStore); ok {
		if guarded == nil {
			return &guardedFactStore{}
		}
		return guarded
	}
	return &guardedFactStore{inner: inner}
}

func (g *guardedFactStore) AppendCommitted(ctx context.Context, scope Scope, records ...FactRecord) ([]CommittedFact, error) {
	if g.inner == nil {
		return nil, errNilFactStore
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}

	prepared := make([]FactRecord, len(records))
	expectedSHA := make([]string, len(records))
	for i, rec := range records {
		if rec.Header.Scope.IsZero() {
			rec.Header.Scope = scope
		} else if rec.Header.Scope != scope {
			return nil, fmt.Errorf("%w: record %q scope %s does not match target %s",
				ErrScopeOwnerMismatch, rec.Header.ID, rec.Header.Scope, scope)
		}
		if err := rec.Validate(); err != nil {
			return nil, err
		}
		if rec.Header.Seq != 0 {
			return nil, fmt.Errorf("durable: record %q preset sequence %d is not allowed on append",
				rec.Header.ID, rec.Header.Seq)
		}
		hexSum := payloadSHA256(rec.Body)
		if rec.Header.PayloadSHA256 != "" && strings.ToLower(rec.Header.PayloadSHA256) != hexSum {
			return nil, fmt.Errorf("durable: record %q payload sha256 %q disagrees with body %q: %w",
				rec.Header.ID, rec.Header.PayloadSHA256, hexSum, ErrArchiveCorrupt)
		}
		rec.Header.PayloadSHA256 = hexSum
		rec.Body = cloneBytes(rec.Body)
		rec.Header.Meta = cloneMeta(rec.Header.Meta)
		prepared[i] = rec
		expectedSHA[i] = hexSum
	}

	committed, err := g.inner.AppendCommitted(ctx, scope, prepared...)
	if err != nil {
		return nil, err
	}
	if len(committed) != len(prepared) {
		return nil, fmt.Errorf("durable: append returned %d committed facts for %d inputs: %w",
			len(committed), len(prepared), ErrArchiveCorrupt)
	}

	out := make([]CommittedFact, len(committed))
	var prevFreshSeq int64
	seenInBatch := make(map[event.EventID]CommittedFact, len(committed))
	for i, c := range committed {
		if c.Header.Scope != scope {
			return nil, fmt.Errorf("durable: committed record %q returned scope %s, want %s: %w",
				prepared[i].Header.ID, c.Header.Scope, scope, ErrArchiveCorrupt)
		}
		if c.Header.ID != prepared[i].Header.ID {
			return nil, fmt.Errorf("durable: committed record %d returned id %q, want %q: %w",
				i, c.Header.ID, prepared[i].Header.ID, ErrArchiveCorrupt)
		}
		if c.Header.Seq < 1 {
			return nil, fmt.Errorf("durable: committed record %q returned invalid seq %d: %w",
				c.Header.ID, c.Header.Seq, ErrArchiveCorrupt)
		}
		if strings.ToLower(c.Header.PayloadSHA256) != expectedSHA[i] {
			return nil, fmt.Errorf("durable: committed record %q returned payload sha256 %q, want %q: %w",
				c.Header.ID, c.Header.PayloadSHA256, expectedSHA[i], ErrArchiveCorrupt)
		}
		c.Header.PayloadSHA256 = expectedSHA[i]
		first, seen := seenInBatch[c.Header.ID]
		if c.Fresh {
			if seen {
				return nil, fmt.Errorf("durable: committed record %q repeated in batch with fresh=true: %w",
					c.Header.ID, ErrArchiveCorrupt)
			}
			if c.Header.Seq <= prevFreshSeq {
				return nil, fmt.Errorf("durable: committed record %q returned non-increasing fresh seq %d after %d: %w",
					c.Header.ID, c.Header.Seq, prevFreshSeq, ErrArchiveCorrupt)
			}
			prevFreshSeq = c.Header.Seq
		} else if seen {
			if c.Header.Seq != first.Header.Seq {
				return nil, fmt.Errorf("durable: committed record %q repeated in batch with seq %d, want %d: %w",
					c.Header.ID, c.Header.Seq, first.Header.Seq, ErrArchiveCorrupt)
			}
			if c.Header.PayloadSHA256 != first.Header.PayloadSHA256 {
				return nil, fmt.Errorf("durable: committed record %q repeated in batch with payload sha256 %q, want %q: %w",
					c.Header.ID, c.Header.PayloadSHA256, first.Header.PayloadSHA256, ErrArchiveCorrupt)
			}
		}
		c.Header.Meta = cloneMeta(c.Header.Meta)
		if !seen {
			seenInBatch[c.Header.ID] = c
		}
		out[i] = c
	}
	return out, nil
}

func (g *guardedFactStore) Get(ctx context.Context, scope Scope, id event.EventID) (FactRecord, bool, error) {
	if g.inner == nil {
		return FactRecord{}, false, errNilFactStore
	}
	if err := ctx.Err(); err != nil {
		return FactRecord{}, false, err
	}
	if err := scope.Validate(); err != nil {
		return FactRecord{}, false, err
	}
	if id == "" {
		return FactRecord{}, false, ErrEventKeyRequired
	}

	rec, ok, err := g.inner.Get(ctx, scope, id)
	if err != nil || !ok {
		return rec, ok, err
	}
	if rec.Header.Scope != scope {
		return FactRecord{}, false, fmt.Errorf("durable: get %q returned scope %s, want %s: %w",
			id, rec.Header.Scope, scope, ErrArchiveCorrupt)
	}
	if rec.Header.ID != id {
		return FactRecord{}, false, fmt.Errorf("durable: get %q returned id %q: %w",
			id, rec.Header.ID, ErrArchiveCorrupt)
	}
	if rec.Header.Seq < 1 {
		return FactRecord{}, false, fmt.Errorf("durable: get %q returned invalid seq %d: %w",
			id, rec.Header.Seq, ErrArchiveCorrupt)
	}
	if err := verifyBodyIntegrity(rec); err != nil {
		return FactRecord{}, false, fmt.Errorf("durable: get %q failed integrity check: %w", id, err)
	}
	rec.Header.PayloadSHA256 = strings.ToLower(rec.Header.PayloadSHA256)
	rec.Body = cloneBytes(rec.Body)
	rec.Header.Meta = cloneMeta(rec.Header.Meta)
	return rec, true, nil
}

func (g *guardedFactStore) Scan(ctx context.Context, query ScanQuery) ([]FactRecord, error) {
	if g.inner == nil {
		return nil, errNilFactStore
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := query.Validate(); err != nil {
		return nil, err
	}

	recs, err := g.inner.Scan(ctx, query)
	if err != nil || recs == nil {
		return recs, err
	}
	if query.Limit > 0 && len(recs) > query.Limit {
		return nil, fmt.Errorf("durable: scan returned %d records above limit %d: %w",
			len(recs), query.Limit, ErrArchiveCorrupt)
	}

	out := make([]FactRecord, len(recs))
	var prevSeq int64
	for i, rec := range recs {
		if rec.Header.Scope != query.Scope {
			return nil, fmt.Errorf("durable: scan record %q returned scope %s, want %s: %w",
				rec.Header.ID, rec.Header.Scope, query.Scope, ErrArchiveCorrupt)
		}
		if rec.Header.ID == "" {
			return nil, fmt.Errorf("durable: scan record %d missing event identity: %w",
				i, ErrArchiveCorrupt)
		}
		if rec.Header.Seq < 1 || rec.Header.Seq <= prevSeq {
			return nil, fmt.Errorf("durable: scan record %q returned out-of-order seq %d after %d: %w",
				rec.Header.ID, rec.Header.Seq, prevSeq, ErrArchiveCorrupt)
		}
		prevSeq = rec.Header.Seq
		if rec.Header.BodyLen < 0 {
			return nil, fmt.Errorf("durable: scan record %q returned negative body length %d: %w",
				rec.Header.ID, rec.Header.BodyLen, ErrArchiveCorrupt)
		}
		if rec.Header.PayloadSHA256 == "" {
			return nil, fmt.Errorf("durable: scan record %q missing payload sha256: %w",
				rec.Header.ID, ErrArchiveCorrupt)
		}
		if query.HeadersOnly {
			rec.Body = nil
		} else {
			if err := verifyBodyIntegrity(rec); err != nil {
				return nil, fmt.Errorf("durable: scan record %q failed integrity check: %w", rec.Header.ID, err)
			}
			rec.Body = cloneBytes(rec.Body)
		}
		rec.Header.PayloadSHA256 = strings.ToLower(rec.Header.PayloadSHA256)
		rec.Header.Meta = cloneMeta(rec.Header.Meta)
		out[i] = rec
	}
	return out, nil
}

func (g *guardedFactStore) ListScopes(ctx context.Context) ([]Scope, error) {
	if g.inner == nil {
		return nil, errNilFactStore
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	scopes, err := g.inner.ListScopes(ctx)
	if err != nil || scopes == nil {
		return scopes, err
	}

	out := make([]Scope, len(scopes))
	for i, scope := range scopes {
		if err := scope.Validate(); err != nil {
			return nil, fmt.Errorf("durable: list scopes returned invalid scope %s: %w", scope, err)
		}
		out[i] = scope
	}
	return out, nil
}

func (g *guardedFactStore) SaveCheckpoint(ctx context.Context, scope Scope, cutSeq int64, payload []byte) error {
	if g.inner == nil {
		return errNilFactStore
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	if cutSeq < 0 {
		return fmt.Errorf("durable: checkpoint cutSeq %d is negative", cutSeq)
	}
	return g.inner.SaveCheckpoint(ctx, scope, cutSeq, cloneBytes(payload))
}

func (g *guardedFactStore) LoadCheckpoint(ctx context.Context, scope Scope) (CheckpointSnapshot, bool, error) {
	if g.inner == nil {
		return CheckpointSnapshot{}, false, errNilFactStore
	}
	if err := ctx.Err(); err != nil {
		return CheckpointSnapshot{}, false, err
	}
	if err := scope.Validate(); err != nil {
		return CheckpointSnapshot{}, false, err
	}

	snap, ok, err := g.inner.LoadCheckpoint(ctx, scope)
	if err != nil || !ok {
		return snap, ok, err
	}
	if snap.CutSeq < 0 {
		return CheckpointSnapshot{}, false, fmt.Errorf("durable: load checkpoint %s returned negative cutSeq %d: %w",
			scope, snap.CutSeq, ErrArchiveCorrupt)
	}
	snap.Payload = cloneBytes(snap.Payload)
	return snap, true, nil
}

func (g *guardedFactStore) Close() error {
	if g.inner == nil {
		return errNilFactStore
	}
	return g.inner.Close()
}

func verifyBodyIntegrity(rec FactRecord) error {
	if rec.Header.BodyLen < 0 || int64(len(rec.Body)) != rec.Header.BodyLen {
		return fmt.Errorf("body length %d disagrees with header length %d: %w",
			len(rec.Body), rec.Header.BodyLen, ErrArchiveCorrupt)
	}
	if rec.Header.PayloadSHA256 == "" {
		return fmt.Errorf("missing payload sha256: %w", ErrArchiveCorrupt)
	}
	if got := payloadSHA256(rec.Body); got != strings.ToLower(rec.Header.PayloadSHA256) {
		return fmt.Errorf("payload sha256 %q disagrees with header %q: %w",
			got, rec.Header.PayloadSHA256, ErrArchiveCorrupt)
	}
	return nil
}

func payloadSHA256(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func cloneBytes(src []byte) []byte {
	if src == nil {
		return nil
	}
	dst := make([]byte, len(src))
	copy(dst, src)
	return dst
}

func cloneMeta(src map[string]string) map[string]string {
	if src == nil {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
