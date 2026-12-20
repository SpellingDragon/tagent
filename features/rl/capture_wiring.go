package rl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
)

// ErrCaptureUnscoped reports a capture the trajectory cannot scope to one
// request view: a capture that cannot name the view of the decision it serves
// cannot fix a snapshot for it.
var ErrCaptureUnscoped = errors.New("rl: the capture cannot be scoped to one request view")

// ErrCaptureViewMissing reports a snapshot asked of the capture itself rather
// than of the scope that carries the view: a request is fixed against the view
// of its own decision, and a viewless snapshot is refused by name instead of
// fixed against an invented view.
var ErrCaptureViewMissing = errors.New("rl: the capture is not scoped to one request view")

// ErrCaptureSnapshotMissing reports a snapshot reference the capture holds no
// snapshot behind: a reference is read back only when its content is held, so
// a missing snapshot is named rather than answered empty.
var ErrCaptureSnapshotMissing = errors.New("rl: the capture holds no snapshot behind the reference")

// ErrCaptureSinkMissing reports a trajectory capture built beside no sink: the
// bounded admission queue is the one write point of a capture, and a capture
// beside none admits nothing.
var ErrCaptureSinkMissing = errors.New("rl: the trajectory capture was built beside no sink")

// ErrCaptureSwapFailed reports a fixed snapshot the capture could not swap out
// of its resident set: the snapshot stays resident and readable, and the
// overrun is named here rather than hidden as a bound the capture kept.
var ErrCaptureSwapFailed = errors.New("rl: the capture could not swap the evicted snapshot out")

// ErrCaptureSeal reports a capture whose seal could not be confirmed after a
// writer failure or a swap release failure.
var ErrCaptureSeal = errors.New("rl: the capture seal failed")

const (
	// DefaultCaptureBudgetBytes is the resident byte budget a capture takes when
	// its construction names none: 64MB of fixed request snapshots.
	DefaultCaptureBudgetBytes int64 = 64 << 20
	// MinCaptureBudgetBytes is the smallest resident budget a capture obeys: a
	// budget below it, a negative one included, is tightened to it, because a set
	// smaller than it keeps no full request view and a negative budget is never
	// read as unlimited.
	MinCaptureBudgetBytes int64 = 1 << 20
	// snapshotResidentOverhead is the bookkeeping allowance one resident snapshot
	// is accounted with beside its encoded bytes: the decoded view is allocated in
	// a size class above the bytes, and the set keeps the struct, the message
	// slice and the map entry beside them.
	snapshotResidentOverhead int64 = 4 << 10
)

// CaptureBudget is the resident bound of one capture's fixed snapshots beside
// the store its evicted snapshots are swapped out to: the resident set stays
// within Bytes, and a snapshot that does not fit leaves the heap for SwapDir
// while its index stays, so it is still read back in fix order.
//
// A capture beside no SwapDir keeps what it fixes resident: there is nowhere to
// swap a view out to, and a release with nowhere to write would be a loss rather
// than a release.
type CaptureBudget struct {
	// Bytes is the resident byte budget of the fixed snapshots; zero takes
	// DefaultCaptureBudgetBytes and a value below MinCaptureBudgetBytes is
	// tightened to the floor.
	Bytes int64
	// SwapDir is the directory evicted snapshots are written to and read back
	// from; an empty directory leaves the fixed snapshots resident.
	SwapDir string
}

// CaptureScope scopes one capture to the request view of one decision: the
// scope carries the view the request was declared against, fixes the snapshot
// of that request and hands back the reference the decision records, while
// records and the seal stay the capture's own.
//
// The scope is what keeps the frozen Capture signature honest: Snapshot is
// handed the request alone, so the view the request runs on is supplied by the
// boundary that declares it and never reconstructed inside the capture.
// The capture boundary holds two rules: one capture is scoped to one decision
// view and never shared across decisions; a view is declared by the boundary and
// never reconstructed inside the capture.
type CaptureScope interface {
	Capture
	// Scope returns the capture of one decision's request view.
	Scope(view ModelViewRef, decisionID event.DecisionID) Capture
}

// TrajectoryCapture is the run-level capture of one trajectory: it keeps the
// safe snapshots it fixed, admits every attempt it observes through one
// bounded sink and seals that sink at the end of the turn it served.
//
// The capture itself is not a request scope: a snapshot is fixed through the
// scope of the decision whose request it is, so a view is never invented here.
// Records and the seal are shared by every scope of the capture, because a
// trajectory is one account however many decisions it spans.
//
//   - A request view is fixed before the request starts and is never rebuilt from the options of a finished call.
//   - An attempt is admitted through the bounded sink and never waits on the writer: a refused record is a named loss, not a blocked request.
//   - A capture seals at the end of the turn it observed and reports what the writer actually confirmed.
//   - The fixed snapshots are a bounded resident set: a snapshot the budget cannot hold leaves the heap for the swap store and stays readable by reference.
type TrajectoryCapture struct {
	id      string
	sink    *CaptureSink
	policy  SnapshotPolicy
	budget  int64
	swapDir string

	mu        sync.Mutex
	seq       uint64
	fixed     []fixedSnapshot
	snapshots map[string]RequestSnapshot
	resident  int64
	evictFrom int
}

var _ CaptureScope = (*TrajectoryCapture)(nil)

// fixedSnapshot is one fixed request snapshot beside the decision whose request
// it was fixed for: the reference is the read handle the decision records, and
// the decision names whose request the content answers. The pair is kept as one
// entry rather than two indexes, so a decision is never read beside a snapshot
// that was fixed for another one. The size is the resident bytes the entry is
// accounted with, kept beside the index so an eviction never encodes the view it
// releases.
type fixedSnapshot struct {
	decision event.DecisionID
	ref      SnapshotRef
	size     int64
}

// NewTrajectoryCaptureWithBudget returns the capture of one trajectory under the
// resident byte budget of its fixed snapshots and the store an evicted snapshot
// is swapped out to. A missing capture identity or sink is refused by name, and
// a budget below the floor is tightened to it rather than obeyed: a capture
// never runs unbounded because it was built with a small bound.
func NewTrajectoryCaptureWithBudget(id string, sink *CaptureSink, policy SnapshotPolicy, budget CaptureBudget) (*TrajectoryCapture, error) {
	if id == "" {
		return nil, ErrCaptureIDMissing
	}
	if sink == nil {
		return nil, ErrCaptureSinkMissing
	}
	bytes := budget.Bytes
	if bytes == 0 {
		bytes = DefaultCaptureBudgetBytes
	}
	if bytes < MinCaptureBudgetBytes {
		bytes = MinCaptureBudgetBytes
	}
	return &TrajectoryCapture{
		id:        id,
		sink:      sink,
		policy:    policy,
		budget:    bytes,
		swapDir:   budget.SwapDir,
		snapshots: map[string]RequestSnapshot{},
	}, nil
}

// CaptureID reports the identity of the capture this trajectory seals under.
func (c *TrajectoryCapture) CaptureID() string {
	if c == nil {
		return ""
	}
	return c.id
}

// Scope returns the capture of one decision's request view: the view the
// request was declared against beside the decision whose request it is.
func (c *TrajectoryCapture) Scope(view ModelViewRef, decisionID event.DecisionID) Capture {
	return &scopedCapture{owner: c, view: view, decisionID: decisionID}
}

// Snapshot refuses a snapshot asked of the capture itself: a view is fixed by
// the scope of the decision that carries it.
func (c *TrajectoryCapture) Snapshot(context.Context, model.Request) (ModelViewRef, error) {
	return ModelViewRef{}, ErrCaptureViewMissing
}

// Record admits one attempt through the capture's bounded sink: admission
// never waits on the writer, and a record a bound refuses is reported with that
// bound rather than dropped in silence.
func (c *TrajectoryCapture) Record(ctx context.Context, attempt AttemptRecord) (CaptureAdmission, error) {
	if c == nil || c.sink == nil {
		return CaptureAdmission{}, ErrCaptureSinkMissing
	}
	return c.sink.Record(ctx, attempt)
}

// Seal closes the capture through its sink and reports the manifest the writer
// confirmed, then releases the resident snapshots to the swap store: a sealed
// capture keeps the views it fixed readable while they leave the heap. A
// second seal returns the first manifest, so the seal of a turn that was
// already sealed is never a second account.
func (c *TrajectoryCapture) Seal(ctx context.Context) (CaptureManifest, error) {
	if c == nil || c.sink == nil {
		return CaptureManifest{}, ErrCaptureSinkMissing
	}
	manifest, err := c.sink.Seal(ctx)
	releaseErr := c.releaseResident()
	if err != nil {
		return manifest, err
	}
	if releaseErr != nil {
		return manifest, releaseErr
	}
	if writeErr := c.WriteError(); writeErr != nil {
		return manifest, fmt.Errorf("%w: %v", ErrCaptureSeal, writeErr)
	}
	return manifest, nil
}

// WriteError reports the last writer failure of the capture's sink, or nil
// while every write reached storage.
func (c *TrajectoryCapture) WriteError() error {
	if c == nil || c.sink == nil {
		return nil
	}
	return c.sink.WriteError()
}

// RecordDecision writes one decision record line through the capture's bounded
// sink and returns the writer's answer: a refused admission or a refused write
// is reported as a named error instead of being dropped silently.
func (c *TrajectoryCapture) RecordDecision(ctx context.Context, record DecisionRecord) error {
	if c == nil || c.sink == nil {
		return ErrCaptureSinkMissing
	}
	return c.sink.recordLineSync(ctx, RecordKindDecision, NewDecisionLine(record))
}

// RecordObservation writes one chain observation record line through the
// capture's bounded sink and returns the writer's answer: a refused admission or
// a refused write is reported as a named error instead of being dropped
// silently.
func (c *TrajectoryCapture) RecordObservation(ctx context.Context, record ChainObservationRecord) error {
	if c == nil || c.sink == nil {
		return ErrCaptureSinkMissing
	}
	return c.sink.recordLineSync(ctx, RecordKindObservation, NewObservationLine(record))
}

// Ledger reports the loss account of the capture's sink.
func (c *TrajectoryCapture) Ledger() CaptureLedger {
	if c == nil || c.sink == nil {
		return CaptureLedger{}
	}
	return c.sink.Ledger()
}

// keep records one fixed snapshot beside the reference it is read back under and
// the decision whose request it was fixed for. The snapshot is kept once per
// reference: the same decision fixing a second snapshot keeps both, each under
// its own identity. The set is bounded: the oldest snapshots are swapped out
// before this one is admitted once the budget cannot hold both, so the resident
// set never peaks above its budget by a whole view.
func (c *TrajectoryCapture) keep(decisionID event.DecisionID, ref SnapshotRef, snapshot RequestSnapshot, size int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	swapErr := c.evictLocked(size)
	c.seq++
	c.fixed = append(c.fixed, fixedSnapshot{decision: decisionID, ref: ref, size: size})
	c.snapshots[ref.SnapshotID] = snapshot
	c.resident += size
	return swapErr
}

// discardSnapshot removes an unconsumed snapshot from memory and the swap store.
func (c *TrajectoryCapture) discardSnapshot(ref SnapshotRef) {
	if c == nil || ref.SnapshotID == "" {
		return
	}
	c.mu.Lock()
	if _, held := c.snapshots[ref.SnapshotID]; held {
		delete(c.snapshots, ref.SnapshotID)
	}
	for i := len(c.fixed) - 1; i >= 0; i-- {
		if c.fixed[i].ref.SnapshotID == ref.SnapshotID {
			if c.resident >= c.fixed[i].size {
				c.resident -= c.fixed[i].size
			} else {
				c.resident = 0
			}
			c.fixed = append(c.fixed[:i], c.fixed[i+1:]...)
			if i < c.evictFrom {
				c.evictFrom--
			}
			break
		}
	}
	swapDir := c.swapDir
	c.mu.Unlock()
	if swapDir != "" {
		_ = os.Remove(filepath.Join(swapDir, swapFileName(ref.SnapshotID)))
	}
}

// evictLocked swaps the oldest resident snapshots out until one snapshot of the
// given size fits the budget, and keeps releasing down to the low-water mark
// once a release is owed: a set pinned at the very boundary swaps out one view
// per fix, while a set released past it amortizes the swap-out over a run of
// fixes. The scans advance one cursor past the entries already released, so
// fixing a snapshot in a long trajectory never rescans the index it already
// evicted. A capture beside no swap store keeps every snapshot resident, and a
// swap that fails keeps its snapshot resident and is reported by name rather
// than counted as a bound the capture kept.
func (c *TrajectoryCapture) evictLocked(admit int64) error {
	if c.swapDir == "" || c.resident+admit <= c.budget {
		return nil
	}
	low := c.lowWater()
	for c.evictFrom < len(c.fixed) && (c.resident > low || c.resident+admit > c.budget) {
		entry := c.fixed[c.evictFrom]
		c.evictFrom++
		if _, held := c.snapshots[entry.ref.SnapshotID]; !held {
			continue
		}
		if err := c.swapOutLocked(entry); err != nil {
			return err
		}
	}
	return nil
}

// lowWater reports the resident bytes an eviction releases the set down to: half
// the budget, so a set that once outgrew its budget is not pinned at the
// boundary and a swap-out covers a run of fixes rather than one.
func (c *TrajectoryCapture) lowWater() int64 {
	return c.budget / 2
}

// swapOutLocked writes one resident snapshot to the swap store and drops its
// content from the heap: the index keeps the entry, so the snapshot still reads
// back in fix order while it leaves the resident set.
func (c *TrajectoryCapture) swapOutLocked(entry fixedSnapshot) error {
	snapshot, held := c.snapshots[entry.ref.SnapshotID]
	if !held {
		return nil
	}
	content, err := MarshalSnapshot(snapshot)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrCaptureSwapFailed, entry.ref.SnapshotID, err)
	}
	if err := writeSwapFile(c.swapDir, entry.ref, content); err != nil {
		return err
	}
	delete(c.snapshots, entry.ref.SnapshotID)
	c.resident -= entry.size
	return nil
}

// readLocked reads one fixed snapshot back by reference: the resident copy when
// the set still holds it, and the swapped-out content — rechecked against the
// reference it was fixed under — when the budget released it.
func (c *TrajectoryCapture) readLocked(ref SnapshotRef) (RequestSnapshot, error) {
	if snapshot, held := c.snapshots[ref.SnapshotID]; held {
		return snapshot, nil
	}
	if c.swapDir == "" {
		return RequestSnapshot{}, fmt.Errorf("%w: %s", ErrCaptureSnapshotMissing, ref.SnapshotID)
	}
	return readSwapFile(c.swapDir, ref)
}

// releaseResident writes every resident snapshot to the swap store and drops it
// from the heap, so a sealed capture holds none of the views it fixed while
// they stay readable in fix order. A swap that fails keeps its snapshot
// resident and reports the named failure rather than counting as a release.
func (c *TrajectoryCapture) releaseResident() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.swapDir == "" {
		return nil
	}
	var errs []error
	for c.evictFrom < len(c.fixed) {
		entry := c.fixed[c.evictFrom]
		c.evictFrom++
		if _, held := c.snapshots[entry.ref.SnapshotID]; !held {
			continue
		}
		if err := c.swapOutLocked(entry); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// nextSnapshotID mints the identity of one request snapshot: the decision it
// was fixed for beside the ordinal of the fix, so two snapshots of one decision
// never share an identity.
func (c *TrajectoryCapture) nextSnapshotID(decisionID event.DecisionID) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprintf("snapshot-%s-%d", decisionID, c.seq+1)
}

// SnapshotRefs reports the references of the snapshots this capture fixed, in
// fix order, as a copy the caller owns.
func (c *TrajectoryCapture) SnapshotRefs() []SnapshotRef {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	refs := make([]SnapshotRef, 0, len(c.fixed))
	for _, one := range c.fixed {
		refs = append(refs, one.ref)
	}
	return refs
}

// DecisionSnapshot is one safe request snapshot read back beside the decision
// whose request it was fixed for: the snapshot is the content, the decision is
// whose request that content answers. A snapshot read without its decision
// would be content no request is owed for, so the two are read together.
type DecisionSnapshot struct {
	// Decision is the decision whose request the snapshot was fixed for.
	Decision event.DecisionID
	// Snapshot is the safe fixed copy of what the model actually saw.
	Snapshot RequestSnapshot
}

// Snapshots reports every safe request snapshot this capture fixed, in fix
// order, each beside the decision whose request it was fixed for, answered from
// the copies the capture keeps or from the swap store it released them to: a
// snapshot reads back as the content it fixed and is never rebuilt from the
// options of a finished call. The slices of one resident snapshot are the kept
// slices, so a caller that writes them edits the kept copy; a released snapshot
// reads back as a copy the caller owns. SnapshotOf is the persisted read that
// rechecks a reference's digest. A capture beside no fixed snapshot answers none.
func (c *TrajectoryCapture) Snapshots() []DecisionSnapshot {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]DecisionSnapshot, 0, len(c.fixed))
	for _, one := range c.fixed {
		snapshot, err := c.readLocked(one.ref)
		if err != nil {
			continue
		}
		out = append(out, DecisionSnapshot{Decision: one.decision, Snapshot: snapshot})
	}
	return out
}

// SnapshotOf reads one fixed snapshot back through its reference: the content
// is rechecked against the reference digest, so a snapshot that does not match
// is refused as a mismatch rather than answered as the referenced one. A
// snapshot the resident budget released reads back from the swap store under the
// same digest recheck.
func (c *TrajectoryCapture) SnapshotOf(ref SnapshotRef) (RequestSnapshot, error) {
	if c == nil {
		return RequestSnapshot{}, ErrCaptureSnapshotMissing
	}
	c.mu.Lock()
	snapshot, held := c.snapshots[ref.SnapshotID]
	swapDir := c.swapDir
	c.mu.Unlock()
	if !held {
		if swapDir == "" {
			return RequestSnapshot{}, fmt.Errorf("%w: %s", ErrCaptureSnapshotMissing, ref.SnapshotID)
		}
		return readSwapFile(swapDir, ref)
	}
	content, err := MarshalSnapshot(snapshot)
	if err != nil {
		return RequestSnapshot{}, err
	}
	if err := VerifySnapshot(ref, content); err != nil {
		return RequestSnapshot{}, err
	}
	return snapshot, nil
}

// scopedCapture is the capture of one decision's request view: it fixes the
// safe snapshot of that request against the view it was declared with and
// hands records and the seal to the trajectory that owns them.
type scopedCapture struct {
	owner      *TrajectoryCapture
	view       ModelViewRef
	decisionID event.DecisionID
}

var _ Capture = (*scopedCapture)(nil)

// Snapshot fixes the safe snapshot of req as it stands before the request
// starts, under the capture's projection policy, and returns the view reference
// the decision records: the reference names the kept snapshot, its digest and
// the read entry it is read back through, and the parameters digest names the
// generation configuration the request actually carried. The snapshot is encoded
// once, so the bytes written to the swap store and bounding the resident set are
// the bytes the reference digests.
//
// The request is observed and never edited, and a view is never rebuilt from
// the options of a finished call. The evidence of the request lands on the
// capture's bounded queue under the reference this fix returns, so an export
// reads the request back through that reference instead of reconstructing it. A
// failure writing the snapshot to the configured swap store is returned as
// ErrCaptureSwapFailed.
func (s *scopedCapture) Snapshot(ctx context.Context, req model.Request) (ModelViewRef, error) {
	if err := ctx.Err(); err != nil {
		return ModelViewRef{}, err
	}
	snapshot, err := SnapshotRequest(s.view, req, s.owner.policy)
	if err != nil {
		return ModelViewRef{}, err
	}
	content, err := MarshalSnapshot(snapshot)
	if err != nil {
		return ModelViewRef{}, err
	}
	ref := snapshotRef(content, s.owner.nextSnapshotID(s.decisionID), "capture/"+s.owner.id+"/"+string(s.decisionID))
	if s.owner.swapDir != "" {
		if err := writeSwapFile(s.owner.swapDir, ref, content); err != nil {
			return ModelViewRef{}, err
		}
	}
	if err := s.owner.keep(s.decisionID, ref, snapshot, int64(len(content))+snapshotResidentOverhead); err != nil {
		s.owner.discardSnapshot(ref)
		return ModelViewRef{}, err
	}
	if err := s.owner.recordEvidence(ctx, RequestEvidenceRecord{DecisionID: s.decisionID, Snapshot: ref}); err != nil {
		s.owner.discardSnapshot(ref)
		return ModelViewRef{}, err
	}
	view := s.view
	view.Snapshot = ref
	view.ParametersDigest = digestBytes(snapshot.Parameters)
	return view, nil
}

// recordEvidence lands the request evidence of one decision through the capture's
// bounded sink, beside the snapshot the evidence names: a capture that could not
// land it reports the refusal by name, which the loop counts as a recording loss.
func (c *TrajectoryCapture) recordEvidence(ctx context.Context, record RequestEvidenceRecord) error {
	if c == nil || c.sink == nil {
		return ErrCaptureSinkMissing
	}
	return c.sink.recordLineSync(ctx, RecordKindRequest, NewRequestEvidenceLine(record))
}

// Record admits one attempt through the trajectory's bounded sink.
func (s *scopedCapture) Record(ctx context.Context, attempt AttemptRecord) (CaptureAdmission, error) {
	return s.owner.Record(ctx, attempt)
}

// Seal closes the trajectory through its bounded sink.
func (s *scopedCapture) Seal(ctx context.Context) (CaptureManifest, error) {
	return s.owner.Seal(ctx)
}

// unversionedMembers records visible names as unversioned view members: the
// loop names each visible tool and skill the request runs with and never
// invents a version beside a member that carries none.
func unversionedMembers(names []string) []VersionedName {
	out := make([]VersionedName, 0, len(names))
	for _, name := range names {
		out = append(out, VersionedName{Name: name})
	}
	return out
}

// digestBytes reports the hex SHA-256 of one parameter body, empty for a body
// that carries no bytes: a digest never stands in for what it cannot name.
func digestBytes(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// swapFileName reports the plain file name one snapshot is swapped out under:
// the digest of its identity, so a decision identity that carries a separator or
// a traversal never reaches out of the swap directory.
func swapFileName(snapshotID string) string {
	sum := sha256.Sum256([]byte(snapshotID))
	return "snapshot-" + hex.EncodeToString(sum[:]) + ".json"
}

// writeSwapFile writes one already-encoded snapshot into the swap store: the
// caller passes MarshalSnapshot output so reading it back rechecks the digest
// the reference carries without encoding twice. A write that fails is reported
// by name and never counted as a swap out.
func writeSwapFile(dir string, ref SnapshotRef, content []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrCaptureSwapFailed, ref.SnapshotID, err)
	}
	if err := os.WriteFile(filepath.Join(dir, swapFileName(ref.SnapshotID)), content, 0o600); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrCaptureSwapFailed, ref.SnapshotID, err)
	}
	return nil
}

// readSwapFile reads one swapped-out snapshot back and rechecks it against the
// reference it was fixed under: a store that holds no such file answers a
// missing snapshot, content that does not match the reference is refused as a
// mismatch, and a file that cannot be read is refused as unreadable.
func readSwapFile(dir string, ref SnapshotRef) (RequestSnapshot, error) {
	content, err := os.ReadFile(filepath.Join(dir, swapFileName(ref.SnapshotID)))
	if errors.Is(err, os.ErrNotExist) {
		return RequestSnapshot{}, fmt.Errorf("%w: %s", ErrCaptureSnapshotMissing, ref.SnapshotID)
	}
	if err != nil {
		return RequestSnapshot{}, fmt.Errorf("%w: %s: %v", ErrSnapshotUnreadable, ref.SnapshotID, err)
	}
	if err := VerifySnapshot(ref, content); err != nil {
		return RequestSnapshot{}, err
	}
	return ParseSnapshot(content)
}
