// Package approval is the approval channel of the tool call pipeline: one
// request per held call, a standard plugin.CallHook that answers Hold, Allow or
// Deny from the current ruling, and a standard plugin.StatefulConsumer that
// persists and restores the request book over one scoped FactStore.
package approval

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// ApprovalStatus is the state one approval request is in.
type ApprovalStatus string

const (
	// ApprovalPending is waiting for an external approver's ruling.
	ApprovalPending ApprovalStatus = "pending"
	// ApprovalApproved lets the held call proceed.
	ApprovalApproved ApprovalStatus = "approved"
	// ApprovalDenied is a terminal refusal of the held call.
	ApprovalDenied ApprovalStatus = "denied"
	// ApprovalExpired is a request that outlived its validity without a ruling.
	ApprovalExpired ApprovalStatus = "expired"
	// ApprovalConsumed is a terminal state recorded once an approved request is used.
	ApprovalConsumed ApprovalStatus = "consumed"
)

// batchApprovalTool is the tool name used by loop storm-fuse approval batches.
const batchApprovalTool = "tagent:tool-call-batch"

// ApprovalConsumerName is the StatefulConsumer name of the approval book.
const ApprovalConsumerName = "approval"

// ApprovalRecordType is the committed fact type the approval book stores.
const ApprovalRecordType = "tagent.approval.request"

var (
	// ErrApprovalNotFound reports a ruling that names no registered request.
	ErrApprovalNotFound = errors.New("approval: no approval request names that identity")
	// ErrApprovalExpired reports a ruling that arrived after the request expired.
	ErrApprovalExpired = errors.New("approval: the approval request expired before it was decided")
	// ErrApprovalRulingUnknown reports a ruling outside Approved and Denied.
	ErrApprovalRulingUnknown = errors.New("approval: the approval response names no known ruling")
	// ErrApprovalIdentityMissing reports a request registration with no identity.
	ErrApprovalIdentityMissing = errors.New("approval: the approval request carries no approval identity")
	// ErrApprovalToolMissing reports a request registration naming no tool.
	ErrApprovalToolMissing = errors.New("approval: the approval request names no tool")
	// ErrApprovalAlreadyDecided reports a ruling attempting to change a terminal ruling.
	ErrApprovalAlreadyDecided = errors.New("approval: the approval request already reached another ruling")
	// ErrApprovalSnapshotInvalid reports a snapshot payload that cannot replace
	// a scope: malformed JSON, a missing or null requests field, duplicate
	// identities, or entries missing required fields or carrying another scope.
	ErrApprovalSnapshotInvalid = errors.New("approval: invalid approval snapshot")
	// ErrApprovalStatusUnknown reports a request status outside the four
	// declared approval states.
	ErrApprovalStatusUnknown = errors.New("approval: the approval request names no known status")
	// ErrApprovalAddressInvalid reports an approval address naming only an agent
	// or only a session; a request address is either zero or complete.
	ErrApprovalAddressInvalid = fmt.Errorf("%w: an approval address names both an agent and a session", durable.ErrScopeIncomplete)
)

// ApprovalSubject is the identity block of one approval request.
type ApprovalSubject struct {
	// ID is the approval identity issued when the call was parked.
	ID string `json:"id"`
	// ToolName is the tool the held call wants to run.
	ToolName string `json:"tool"`
	// ArgsDigest is the digest of the exact argument bytes the call carries.
	ArgsDigest string `json:"args_digest"`
}

// ApprovalEvidence is the block an approver reads to decide one held call.
type ApprovalEvidence struct {
	// ArgsPreview is the bounded preview of the arguments.
	ArgsPreview string `json:"args_preview"`
	// RiskLevel is the risk grade the ruling was rendered at.
	RiskLevel string `json:"risk"`
	// RuleID names the rule the ruling came from, if one matched.
	RuleID string `json:"rule_id,omitempty"`
	// Reason is the readable reason the call was held.
	Reason string `json:"reason"`
}

// ApprovalState is the block that reports where one request stands.
type ApprovalState struct {
	// CreatedMs is the registration time in Unix milliseconds.
	CreatedMs int64 `json:"created_ms"`
	// ExpiresMs is the moment the request loses its validity in Unix milliseconds.
	ExpiresMs int64 `json:"expires_ms"`
	// Status is the state the request is in.
	Status ApprovalStatus `json:"status"`
	// DecidedBy names the approver whose ruling took effect.
	DecidedBy string `json:"decided_by,omitempty"`
}

// ApprovalRequest is one request for an external ruling over one held call.
type ApprovalRequest struct {
	ApprovalSubject
	ApprovalEvidence
	ApprovalState
	// Address is the session address that carries the held call; empty for a
	// framework-scoped request.
	Address event.Address `json:"address,omitempty"`
}

// EffectiveStatus answers the status the request stands in at nowMs, treating
// pending, denied, or unconsumed approved requests past ExpiresMs as expired.
func (r ApprovalRequest) EffectiveStatus(nowMs int64) ApprovalStatus {
	if (r.Status == ApprovalPending || r.Status == ApprovalDenied || r.Status == ApprovalApproved) && r.ExpiresMs > 0 && nowMs > r.ExpiresMs {
		return ApprovalExpired
	}
	return r.Status
}

// ArgsDigest computes the argument digest of one call.
func ArgsDigest(jsonArgs []byte) string {
	sum := sha256.Sum256(jsonArgs)
	return hex.EncodeToString(sum[:])
}

// ApprovalOption configures an approval manager at construction.
type ApprovalOption func(*ApprovalManager)

// WithApprovalClock injects the clock the manager reads.
func WithApprovalClock(now func() time.Time) ApprovalOption {
	return func(a *ApprovalManager) {
		if now != nil {
			a.now = now
		}
	}
}

// WithApprovalStore attaches the single-layer FactStore the book persists to.
func WithApprovalStore(store durable.FactStore) ApprovalOption {
	return func(a *ApprovalManager) { a.store = store }
}

// WithRequiredTools names the tools this hook holds for approval until a ruling
// lands. An empty list leaves the hook a pure ruling reader over requests
// registered through Request.
func WithRequiredTools(tools ...string) ApprovalOption {
	return func(a *ApprovalManager) {
		for _, tool := range tools {
			if tool != "" {
				a.required[tool] = true
			}
		}
	}
}

// ApprovalManager is the approval book: one request per held call, persisted as
// facts in single-layer FactStore, answering the CallHook ruling and the
// StatefulConsumer snapshot/restore contract. A request carrying a complete
// session address lives entirely in durable.Session(addr) — its request facts,
// decision facts and snapshot slices; a request without a complete address
// lives in durable.Framework().
type ApprovalManager struct {
	writeMu   sync.Mutex
	mu        sync.RWMutex
	now       func() time.Time
	ttl       time.Duration
	store     durable.FactStore
	committer func(ctx context.Context, record durable.FactRecord) (durable.CommittedFact, error)
	required  map[string]bool
	requests  map[string]*ApprovalRequest
	byKey     map[string]string
	onPending []func(ApprovalRequest)
}

var (
	_ plugin.StatefulConsumer = (*ApprovalManager)(nil)
)

// NewApprovalManager returns an approval manager persisted through the attached
// FactStore.
func NewApprovalManager(ttl time.Duration, opts ...ApprovalOption) *ApprovalManager {
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	a := &ApprovalManager{
		now:      time.Now,
		ttl:      ttl,
		required: map[string]bool{},
		requests: map[string]*ApprovalRequest{},
		byKey:    map[string]string{},
	}
	for _, opt := range opts {
		opt(a)
	}
	return a
}

// scopeOfAddress maps the zero address to the framework scope and a complete
// address to its session scope; a partial address is refused by name.
func scopeOfAddress(addr event.Address) (durable.Scope, error) {
	if addr.IsZero() {
		return durable.Framework(), nil
	}
	if !addr.IsComplete() {
		return durable.Scope{}, fmt.Errorf("%w: agent %q session %q", ErrApprovalAddressInvalid, addr.AgentID, addr.SessionID)
	}
	return durable.Session(addr), nil
}

// requestScopeKey names the scope part of one lookup key.
func requestScopeKey(addr event.Address) string {
	if addr.IsComplete() {
		return "session\x00" + string(addr.AgentID) + "\x00" + string(addr.SessionID)
	}
	return "framework"
}

// requestKey builds the lookup identity of one address, tool and digest triple.
func requestKey(addr event.Address, tool, digest string) string {
	return requestScopeKey(addr) + "\x00" + tool + "\x00" + digest
}

// requestInScope reports whether one request belongs to the named scope.
func requestInScope(req *ApprovalRequest, scope durable.Scope) bool {
	if req == nil {
		return false
	}
	if scope.IsFramework() {
		return req.Address.IsZero()
	}
	addr, ok := scope.Address()
	return ok && req.Address == addr
}

// validateApprovalRequestFields refuses a request missing its identity, tool,
// digest, declared status or a zero-or-complete address.
func validateApprovalRequestFields(req ApprovalRequest) error {
	if req.ID == "" {
		return ErrApprovalIdentityMissing
	}
	if strings.TrimSpace(req.ToolName) == "" {
		return ErrApprovalToolMissing
	}
	if strings.TrimSpace(req.ArgsDigest) == "" {
		return fmt.Errorf("approval: request %s names no argument digest", req.ID)
	}
	switch req.Status {
	case ApprovalPending, ApprovalApproved, ApprovalDenied, ApprovalExpired, ApprovalConsumed:
	default:
		return fmt.Errorf("%w: request %s states %q", ErrApprovalStatusUnknown, req.ID, req.Status)
	}
	if !req.Address.IsZero() && !req.Address.IsComplete() {
		return fmt.Errorf("%w: request %s agent %q session %q", ErrApprovalAddressInvalid, req.ID, req.Address.AgentID, req.Address.SessionID)
	}
	return nil
}

// statusPreference ranks an effective status for choosing one lookup winner.
func statusPreference(status ApprovalStatus) int {
	switch status {
	case ApprovalPending:
		return 3
	case ApprovalApproved:
		return 2
	case ApprovalDenied:
		return 1
	default:
		return 0
	}
}

// preferRequest reports whether candidate wins over current for the same
// lookup key: a live pending request first, then approved, denied, expired,
// then the newer registration and the smaller identity.
func preferRequest(candidate, current *ApprovalRequest, nowMs int64) bool {
	if candidate == nil {
		return false
	}
	if current == nil {
		return true
	}
	candidateRank := statusPreference(candidate.EffectiveStatus(nowMs))
	currentRank := statusPreference(current.EffectiveStatus(nowMs))
	if candidateRank != currentRank {
		return candidateRank > currentRank
	}
	if candidate.CreatedMs != current.CreatedMs {
		return candidate.CreatedMs > current.CreatedMs
	}
	return candidate.ID < current.ID
}

// rebuildByKeyLocked rebuilds the scoped lookup index from the request book.
// The caller holds the write lock.
func (a *ApprovalManager) rebuildByKeyLocked() {
	byKey := make(map[string]string, len(a.requests))
	nowMs := a.now().UnixMilli()
	for _, req := range a.requests {
		if req == nil || strings.TrimSpace(req.ToolName) == "" || strings.TrimSpace(req.ArgsDigest) == "" {
			continue
		}
		if !req.Address.IsZero() && !req.Address.IsComplete() {
			continue
		}
		key := requestKey(req.Address, req.ToolName, req.ArgsDigest)
		bestID, held := byKey[key]
		if !held || preferRequest(req, a.requests[bestID], nowMs) {
			byKey[key] = req.ID
		}
	}
	a.byKey = byKey
}

// lookupScopedLocked answers the request of one address, tool and digest
// triple. The caller holds the lock.
func (a *ApprovalManager) lookupScopedLocked(addr event.Address, tool, digest string) *ApprovalRequest {
	id, held := a.byKey[requestKey(addr, tool, digest)]
	if !held {
		return nil
	}
	return a.requests[id]
}

// lookupScoped answers a copy of the request of one address, tool and digest
// with its effective status at the current clock.
func (a *ApprovalManager) lookupScoped(addr event.Address, tool, digest string) *ApprovalRequest {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	req := a.lookupScopedLocked(addr, tool, digest)
	if req == nil {
		return nil
	}
	dup := *req
	dup.Status = dup.EffectiveStatus(a.now().UnixMilli())
	return &dup
}

// mintApprovalID issues an approval identity when a caller registers without
// one.
func mintApprovalID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("approval-%d", time.Now().UnixNano())
	}
	return "approval-" + hex.EncodeToString(raw[:])
}

// cloneRequest returns a copy of one request that callers may read freely.
func cloneRequest(req *ApprovalRequest) *ApprovalRequest {
	if req == nil {
		return nil
	}
	dup := *req
	return &dup
}

// Name reports the StatefulConsumer name of the approval book.
func (a *ApprovalManager) Name() string { return ApprovalConsumerName }

// approvalFactRecord encodes one request as its durable fact record under the request scope.
func (a *ApprovalManager) approvalFactRecord(req ApprovalRequest) (durable.FactRecord, error) {
	scope, err := scopeOfAddress(req.Address)
	if err != nil {
		return durable.FactRecord{}, err
	}
	body, err := encodeRequest(req)
	if err != nil {
		return durable.FactRecord{}, err
	}
	return durable.FactRecord{
		Header: durable.FactHeader{
			ID:        event.EventID("approval/request/" + req.ID + "/" + string(req.Status)),
			Scope:     scope,
			Timestamp: a.now().UTC(),
			Type:      ApprovalRecordType,
			BodyLen:   int64(len(body)),
			Summary:   req.ToolName + " " + string(req.Status),
		},
		Body: body,
	}, nil
}

// persistApprovalFact writes one request through the fenced committer or fact store without holding a.mu.
func (a *ApprovalManager) persistApprovalFact(ctx context.Context, req ApprovalRequest, committer func(ctx context.Context, record durable.FactRecord) (durable.CommittedFact, error), store durable.FactStore) error {
	if committer == nil && store == nil {
		return nil
	}
	record, err := a.approvalFactRecord(req)
	if err != nil {
		return err
	}
	if committer != nil {
		if _, err := committer(ctx, record); err != nil {
			return fmt.Errorf("approval: persist request %s: %w", req.ID, err)
		}
		return nil
	}
	if _, err := store.AppendCommitted(ctx, record.Header.Scope, record); err != nil {
		return fmt.Errorf("approval: persist request %s: %w", req.ID, err)
	}
	return nil
}

// canAdvanceStatus reports whether a committed record may move an existing request forward.
func canAdvanceStatus(from, to ApprovalStatus) bool {
	if from == ApprovalPending {
		return to != ApprovalPending
	}
	return from == ApprovalApproved && to == ApprovalConsumed
}

// recordCommittedLocked folds a persisted request into the in-memory index idempotently.
func (a *ApprovalManager) recordCommittedLocked(req ApprovalRequest) {
	if a.requests == nil {
		a.requests = map[string]*ApprovalRequest{}
	}
	if prior, held := a.requests[req.ID]; held && !canAdvanceStatus(prior.Status, req.Status) {
		return
	}
	dup := req
	a.requests[req.ID] = &dup
	a.rebuildByKeyLocked()
}

// Apply folds one committed approval record of the named scope into the book.
// A repeated terminal record is idempotent, and a pending record never reverts
// an identity that already reached a terminal status.
func (a *ApprovalManager) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a == nil || record.Type != ApprovalRecordType {
		return nil
	}
	if _, err := scopeOfAddress(scope); err != nil {
		return err
	}
	req, err := decodeRequest(record.Body)
	if err != nil {
		return fmt.Errorf("approval: decode record %s: %w", record.ID, err)
	}
	if err := validateApprovalRequestFields(req); err != nil {
		return fmt.Errorf("approval: record %s: %w", record.ID, err)
	}
	if req.Address != scope {
		return fmt.Errorf("%w: record %s states address %s/%s under scope %s/%s",
			durable.ErrScopeOwnerMismatch, record.ID, req.Address.AgentID, req.Address.SessionID, scope.AgentID, scope.SessionID)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.requests == nil {
		a.requests = map[string]*ApprovalRequest{}
		a.byKey = map[string]string{}
	}
	if prior, held := a.requests[req.ID]; held && !canAdvanceStatus(prior.Status, req.Status) {
		return nil
	}
	dup := req
	a.requests[req.ID] = &dup
	a.rebuildByKeyLocked()
	return nil
}

// Snapshot states the approval requests of one scope as explicit JSON: the zero
// address answers the framework scope and a complete address answers that
// session scope. An empty book answers {"requests":[]}, never null.
func (a *ApprovalManager) Snapshot(ctx context.Context, address event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a == nil {
		return []byte(`{"requests":[]}`), nil
	}
	scope, err := scopeOfAddress(address)
	if err != nil {
		return nil, err
	}
	a.mu.RLock()
	now := a.now().UnixMilli()
	out := make([]ApprovalRequest, 0, len(a.requests))
	for _, req := range a.requests {
		if !requestInScope(req, scope) {
			continue
		}
		dup := *req
		dup.Status = dup.EffectiveStatus(now)
		out = append(out, dup)
	}
	a.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return encodeSnapshot(out)
}

// Restore replaces the whole approval book state of one scope with the stated
// payload and leaves every other scope untouched. An empty JSON object "{}"
// resets the target scope so the coordinator can replay from Seq 1; any other
// invalid payload or cross-scope entry is refused before memory changes.
func (a *ApprovalManager) Restore(ctx context.Context, address event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a == nil {
		return nil
	}
	targetScope, err := scopeOfAddress(address)
	if err != nil {
		return err
	}
	var requests []ApprovalRequest
	if !bytes.Equal(bytes.TrimSpace(data), []byte("{}")) {
		requests, err = decodeSnapshot(data)
		if err != nil {
			return err
		}
	}
	seen := make(map[string]bool, len(requests))
	validated := make([]ApprovalRequest, 0, len(requests))
	for _, req := range requests {
		if err := validateApprovalRequestFields(req); err != nil {
			return fmt.Errorf("%w: %w", ErrApprovalSnapshotInvalid, err)
		}
		if seen[req.ID] {
			return fmt.Errorf("%w: snapshot states request %s twice", ErrApprovalSnapshotInvalid, req.ID)
		}
		seen[req.ID] = true
		if !requestInScope(&req, targetScope) {
			return fmt.Errorf("%w: snapshot request %s belongs to another scope", ErrApprovalSnapshotInvalid, req.ID)
		}
		validated = append(validated, req)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.requests == nil {
		a.requests = map[string]*ApprovalRequest{}
	}
	for id, req := range a.requests {
		if req == nil || requestInScope(req, targetScope) {
			delete(a.requests, id)
		}
	}
	for _, req := range validated {
		dup := req
		a.requests[req.ID] = &dup
	}
	a.rebuildByKeyLocked()
	return nil
}

// Request registers one pending approval request under id (minted when empty)
// in the framework scope and persists it. A repeat of (tool, argsDigest)
// returns the standing request.
func (a *ApprovalManager) Request(ctx context.Context, id, tool string, jsonArgs []byte, risk, rule, reason string) (*ApprovalRequest, error) {
	return a.RequestIn(ctx, event.Address{}, id, tool, jsonArgs, risk, rule, reason)
}

// RequestIn registers one pending approval request carried by the named
// address and persists it in durable.Session(addr) for a complete address or
// in durable.Framework() for the zero address. A repeat of (address, tool,
// argsDigest) returns the standing request.
func (a *ApprovalManager) RequestIn(ctx context.Context, address event.Address, id, tool string, jsonArgs []byte, risk, rule, reason string) (*ApprovalRequest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a == nil {
		return nil, ErrApprovalIdentityMissing
	}
	if strings.TrimSpace(tool) == "" {
		return nil, ErrApprovalToolMissing
	}
	if _, err := scopeOfAddress(address); err != nil {
		return nil, err
	}
	explicitID := id != ""
	if id == "" {
		id = mintApprovalID()
	}
	digest := ArgsDigest(jsonArgs)
	writeLocked := true
	a.writeMu.Lock()
	defer func() {
		if writeLocked {
			a.writeMu.Unlock()
		}
	}()
	a.mu.Lock()
	if a.requests == nil {
		a.requests = map[string]*ApprovalRequest{}
	}
	if a.byKey == nil {
		a.rebuildByKeyLocked()
	}
	nowMs := a.now().UnixMilli()
	if existing, held := a.requests[id]; held {
		if existing.Address == address && existing.ToolName == tool && existing.ArgsDigest == digest {
			out := *existing
			out.Status = out.EffectiveStatus(nowMs)
			a.mu.Unlock()
			return &out, nil
		}
		existingID := existing.ID
		a.mu.Unlock()
		return nil, fmt.Errorf("approval: request identity %s already names another approval subject", existingID)
	}
	if prior := a.lookupScopedLocked(address, tool, digest); prior != nil {
		status := prior.EffectiveStatus(nowMs)
		reuse := false
		if explicitID {
			reuse = tool != batchApprovalTool && status == ApprovalPending
		} else {
			reuse = status == ApprovalPending || status == ApprovalApproved || status == ApprovalDenied
		}
		if reuse {
			out := *prior
			out.Status = status
			a.mu.Unlock()
			return &out, nil
		}
	}
	req := ApprovalRequest{
		ApprovalSubject:  ApprovalSubject{ID: id, ToolName: tool, ArgsDigest: digest},
		ApprovalEvidence: ApprovalEvidence{ArgsPreview: truncateArgs(string(jsonArgs), 500), RiskLevel: risk, RuleID: rule, Reason: reason},
		ApprovalState:    ApprovalState{CreatedMs: nowMs, ExpiresMs: nowMs + a.ttl.Milliseconds(), Status: ApprovalPending},
		Address:          address,
	}
	committer, store := a.committer, a.store
	a.mu.Unlock()
	if err := a.persistApprovalFact(ctx, req, committer, store); err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.recordCommittedLocked(req)
	out := cloneRequest(&req)
	callbacks := slices.Clone(a.onPending)
	a.mu.Unlock()
	writeLocked = false
	a.writeMu.Unlock()
	notifyPending(callbacks, out)
	return out, nil
}

// consumeApprovedLocked persists ApprovalConsumed for an approved request and returns the pre-consumption snapshot.
// The caller holds a.writeMu and a.mu on entry and a.mu is released before returning.
func (a *ApprovalManager) consumeApprovedLocked(ctx context.Context, prior *ApprovalRequest) (*ApprovalRequest, error) {
	approved := *prior
	approved.Status = ApprovalApproved
	consumed := *prior
	consumed.Status = ApprovalConsumed
	committer, store := a.committer, a.store
	a.mu.Unlock()
	if err := a.persistApprovalFact(ctx, consumed, committer, store); err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.recordCommittedLocked(consumed)
	a.mu.Unlock()
	return &approved, nil
}

// ResolveHold returns the standing request for (addr, tool, argsDigest), consumes
// an approved ticket once by persisting ApprovalConsumed, or mints a fresh pending
// request when none stands or the prior request expired or was consumed.
func (a *ApprovalManager) ResolveHold(ctx context.Context, addr event.Address, tool string, args []byte, risk, rule, reason, ref string) (*ApprovalRequest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a == nil {
		return nil, ErrApprovalIdentityMissing
	}
	if strings.TrimSpace(tool) == "" {
		return nil, ErrApprovalToolMissing
	}
	if _, err := scopeOfAddress(addr); err != nil {
		return nil, err
	}
	digest := ArgsDigest(args)
	writeLocked := true
	a.writeMu.Lock()
	defer func() {
		if writeLocked {
			a.writeMu.Unlock()
		}
	}()
	a.mu.Lock()
	if a.requests == nil {
		a.requests = map[string]*ApprovalRequest{}
		a.byKey = map[string]string{}
	}
	nowMs := a.now().UnixMilli()
	if ref != "" {
		if byRef, ok := a.requests[ref]; ok && byRef != nil && byRef.Address == addr && byRef.ToolName == tool && byRef.ArgsDigest == digest {
			status := byRef.EffectiveStatus(nowMs)
			if status == ApprovalApproved {
				return a.consumeApprovedLocked(ctx, byRef)
			}
			if status == ApprovalPending || status == ApprovalDenied {
				out := *byRef
				out.Status = status
				a.mu.Unlock()
				return &out, nil
			}
		}
	}
	if prior := a.lookupScopedLocked(addr, tool, digest); prior != nil {
		status := prior.EffectiveStatus(nowMs)
		if status == ApprovalApproved {
			return a.consumeApprovedLocked(ctx, prior)
		}
		if status == ApprovalPending || status == ApprovalDenied {
			out := *prior
			out.Status = status
			a.mu.Unlock()
			return &out, nil
		}
	}
	id := mintApprovalID()
	if ref != "" && a.requests[ref] == nil {
		id = ref
	}
	req := ApprovalRequest{
		ApprovalSubject:  ApprovalSubject{ID: id, ToolName: tool, ArgsDigest: digest},
		ApprovalEvidence: ApprovalEvidence{ArgsPreview: truncateArgs(string(args), 500), RiskLevel: risk, RuleID: rule, Reason: reason},
		ApprovalState:    ApprovalState{CreatedMs: nowMs, ExpiresMs: nowMs + a.ttl.Milliseconds(), Status: ApprovalPending},
		Address:          addr,
	}
	committer, store := a.committer, a.store
	a.mu.Unlock()
	if err := a.persistApprovalFact(ctx, req, committer, store); err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.recordCommittedLocked(req)
	out := cloneRequest(&req)
	callbacks := slices.Clone(a.onPending)
	a.mu.Unlock()
	writeLocked = false
	a.writeMu.Unlock()
	notifyPending(callbacks, out)
	return out, nil
}

func truncateArgs(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

// Decide records the ruling of one approval request and persists it in the
// request's own scope. An expired request answers ErrApprovalExpired and a
// terminal request answers ErrApprovalAlreadyDecided on a different ruling.
func (a *ApprovalManager) Decide(id string, status ApprovalStatus, by string) (*ApprovalRequest, error) {
	if a == nil {
		return nil, ErrApprovalNotFound
	}
	if status != ApprovalApproved && status != ApprovalDenied {
		return nil, ErrApprovalRulingUnknown
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	a.mu.Lock()
	req, held := a.requests[id]
	if !held {
		a.mu.Unlock()
		return nil, ErrApprovalNotFound
	}
	nowMs := a.now().UnixMilli()
	effective := req.EffectiveStatus(nowMs)
	if effective == ApprovalExpired {
		req.Status = ApprovalExpired
		a.mu.Unlock()
		return nil, ErrApprovalExpired
	}
	if req.Status != ApprovalPending {
		if req.Status == status {
			out := cloneRequest(req)
			a.mu.Unlock()
			return out, nil
		}
		a.mu.Unlock()
		return nil, ErrApprovalAlreadyDecided
	}
	updated := *req
	updated.Status = status
	updated.DecidedBy = by
	committer, store := a.committer, a.store
	a.mu.Unlock()
	if err := a.persistApprovalFact(context.Background(), updated, committer, store); err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.recordCommittedLocked(updated)
	out := cloneRequest(&updated)
	a.mu.Unlock()
	return out, nil
}

// Lookup reports the request of one (tool, argsDigest) pair with its effective
// status, or nil when no request stands for it.
func (a *ApprovalManager) Lookup(tool, argsDigest string) *ApprovalRequest {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	nowMs := a.now().UnixMilli()
	var best *ApprovalRequest
	for _, req := range a.requests {
		if req == nil || req.ToolName != tool || req.ArgsDigest != argsDigest {
			continue
		}
		if preferRequest(req, best, nowMs) {
			best = req
		}
	}
	if best == nil {
		return nil
	}
	dup := *best
	dup.Status = dup.EffectiveStatus(nowMs)
	return &dup
}

// Pending answers every request still awaiting a ruling in identity order.
func (a *ApprovalManager) Pending() []*ApprovalRequest {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	now := a.now().UnixMilli()
	var out []*ApprovalRequest
	for _, req := range a.requests {
		if req.EffectiveStatus(now) == ApprovalPending {
			out = append(out, cloneRequest(req))
		}
	}
	a.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// PreCall returns a Hold verdict for tools listed in required and Allow otherwise.
// Ticket minting and approval resolution happen in the execution loop through ResolveHold.
func (a *ApprovalManager) PreCall(ctx context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
	if err := ctx.Err(); err != nil {
		return in, plugin.Deny(err.Error(), "error"), err
	}
	if a == nil {
		return in, plugin.Allow(), nil
	}
	if _, err := scopeOfAddress(in.Address); err != nil {
		return in, plugin.Deny(err.Error(), "approval.error"), err
	}
	a.mu.RLock()
	needs := a.required[in.ToolName]
	a.mu.RUnlock()
	if needs {
		return in, plugin.Hold("call requires approval", "approval.required", ""), nil
	}
	return in, plugin.Allow(), nil
}

// CallHook returns the approval PreCall as a standard plugin.CallHook.
func (a *ApprovalManager) CallHook() plugin.CallHook {
	return plugin.CallHook(func(ctx context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		return a.PreCall(ctx, in)
	})
}

// WithApprovalFactCommitter attaches the fenced commit callback for approval facts.
func WithApprovalFactCommitter(fn func(ctx context.Context, record durable.FactRecord) (durable.CommittedFact, error)) ApprovalOption {
	return func(a *ApprovalManager) { a.committer = fn }
}

// BindFactCommitter wires the coordinator fenced commit entry onto the approval manager.
func (a *ApprovalManager) BindFactCommitter(fn func(ctx context.Context, record durable.FactRecord) (durable.CommittedFact, error)) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.committer = fn
	a.mu.Unlock()
}

// OnPending registers a callback invoked after a new pending approval request is persisted.
func (a *ApprovalManager) OnPending(fn func(ApprovalRequest)) {
	if a == nil || fn == nil {
		return
	}
	a.mu.Lock()
	a.onPending = append(a.onPending, fn)
	a.mu.Unlock()
}

// notifyPending invokes a snapshot of pending callbacks outside manager locks.
func notifyPending(callbacks []func(ApprovalRequest), req *ApprovalRequest) {
	if req == nil || len(callbacks) == 0 {
		return
	}
	for _, fn := range callbacks {
		if fn != nil {
			fn(*cloneRequest(req))
		}
	}
}

// LookupIn reports the request matching (addr, tool, argsDigest) within the given scope.
func (a *ApprovalManager) LookupIn(addr event.Address, tool, argsDigest string) *ApprovalRequest {
	return a.lookupScoped(addr, tool, argsDigest)
}

// LookupByID reports the request matching id with its effective status at the current clock.
func (a *ApprovalManager) LookupByID(id string) *ApprovalRequest {
	if a == nil || id == "" {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	req := a.requests[id]
	if req == nil {
		return nil
	}
	dup := *req
	dup.Status = dup.EffectiveStatus(a.now().UnixMilli())
	return &dup
}

// ConsumeApproved transitions an approved request in addr to ApprovalConsumed and returns its pre-consumption state.
func (a *ApprovalManager) ConsumeApproved(ctx context.Context, addr event.Address, id string) (*ApprovalRequest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a == nil || id == "" {
		return nil, ErrApprovalNotFound
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	a.mu.Lock()
	req, held := a.requests[id]
	if !held || req == nil {
		a.mu.Unlock()
		return nil, ErrApprovalNotFound
	}
	if req.Address != addr {
		a.mu.Unlock()
		return nil, fmt.Errorf("%w: request %s belongs to another scope", durable.ErrScopeOwnerMismatch, id)
	}
	status := req.EffectiveStatus(a.now().UnixMilli())
	if status == ApprovalApproved {
		return a.consumeApprovedLocked(ctx, req)
	}
	out := *req
	out.Status = status
	a.mu.Unlock()
	return &out, nil
}
