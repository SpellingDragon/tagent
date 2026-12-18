// Package approval is the approval channel of the tool call pipeline: one
// request per held call, a standard plugin.CallHook that answers Hold, Allow or
// Deny from the current ruling, and a standard plugin.StatefulConsumer that
// persists and restores the request book over one scoped FactStore.
package approval

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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
)

// ApprovalConsumerName is the StatefulConsumer name of the approval book.
const ApprovalConsumerName = "approval"

// ApprovalRecordType is the committed fact type the approval book stores.
const ApprovalRecordType = "tagent.approval.request"

// MetaHoldRequested and its sibling keys carry the delegated hold protocol on
// CallPayload.Meta so an upstream governance hook delegates ticket minting to
// the approval PreCall without coupling to the approval package.
const (
	// MetaHoldRequested marks a call whose ruling is delegated to approval;
	// the value "true" asks PreCall to mint or reuse a pending request.
	MetaHoldRequested = "tagent.approval.hold_requested"
	// MetaHoldReason carries the readable hold reason for the minted request.
	MetaHoldReason = "tagent.approval.hold_reason"
	// MetaHoldRule carries the matched rule identity for the minted request.
	MetaHoldRule = "tagent.approval.hold_rule"
	// MetaHoldRisk carries the risk grade for the minted request.
	MetaHoldRisk = "tagent.approval.hold_risk"
)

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
// an unresolved past-validity request as expired.
func (r ApprovalRequest) EffectiveStatus(nowMs int64) ApprovalStatus {
	if r.Status == ApprovalPending && r.ExpiresMs > 0 && nowMs > r.ExpiresMs {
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
	mu       sync.RWMutex
	now      func() time.Time
	ttl      time.Duration
	store    durable.FactStore
	required map[string]bool
	requests map[string]*ApprovalRequest
	byKey    map[string]string
}

var (
	_ plugin.StatefulConsumer = (*ApprovalManager)(nil)
)

// scopeLister names the optional FactStore capability BindStore uses to load
// every stored scope instead of the framework scope alone.
type scopeLister interface {
	ListScopes(ctx context.Context) ([]durable.Scope, error)
}

// NewApprovalManager returns an approval manager. The dir parameter is kept in
// the signature for the composition root's wiring; the book persists through
// the attached FactStore rather than sidecar files.
func NewApprovalManager(dir string, ttl time.Duration, opts ...ApprovalOption) *ApprovalManager {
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
	_ = dir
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

// addressOfScope answers the address a validated scope names for the
// StatefulConsumer face: zero for the framework scope and the session address
// for a session scope.
func addressOfScope(scope durable.Scope) (event.Address, error) {
	if err := scope.Validate(); err != nil {
		return event.Address{}, err
	}
	if addr, ok := scope.Address(); ok {
		return addr, nil
	}
	return event.Address{}, nil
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
	case ApprovalPending, ApprovalApproved, ApprovalDenied, ApprovalExpired:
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

// BindStore attaches the single-layer FactStore the book persists to and loads
// every stored approval request from the framework scope and every listed
// session scope.
func (a *ApprovalManager) BindStore(ctx context.Context, store durable.FactStore) error {
	if a == nil || store == nil {
		return nil
	}
	scopes := []durable.Scope{durable.Framework()}
	if lister, ok := store.(scopeLister); ok {
		listed, err := lister.ListScopes(ctx)
		if err != nil {
			return fmt.Errorf("approval: list scopes: %w", err)
		}
		hasFramework := false
		scopes = scopes[:0]
		for _, scope := range listed {
			if scope.IsFramework() {
				hasFramework = true
			}
			scopes = append(scopes, scope)
		}
		if !hasFramework {
			scopes = append([]durable.Scope{durable.Framework()}, scopes...)
		}
	}
	a.mu.Lock()
	a.store = store
	a.mu.Unlock()
	for _, scope := range scopes {
		if err := scope.Validate(); err != nil {
			return fmt.Errorf("approval: load requests: %w", err)
		}
		addr, err := addressOfScope(scope)
		if err != nil {
			return fmt.Errorf("approval: load requests: %w", err)
		}
		records, err := store.Scan(ctx, durable.ScanQuery{Scope: scope, Types: []string{ApprovalRecordType}})
		if err != nil {
			return fmt.Errorf("approval: load requests from %s: %w", scope, err)
		}
		sort.Slice(records, func(i, j int) bool {
			if records[i].Header.Seq != records[j].Header.Seq {
				return records[i].Header.Seq < records[j].Header.Seq
			}
			return records[i].Header.ID < records[j].Header.ID
		})
		for _, record := range records {
			fact := plugin.CommittedFact{
				ID: record.Header.ID, Seq: record.Header.Seq, Timestamp: record.Header.Timestamp,
				Type: record.Header.Type, Summary: record.Header.Summary, Meta: record.Header.Meta, Body: record.Body,
			}
			if err := a.Apply(ctx, addr, fact); err != nil {
				return err
			}
		}
	}
	return nil
}

// persistLocked writes one request record to the attached store under the
// request's own scope. The caller holds the write lock.
func (a *ApprovalManager) persistLocked(ctx context.Context, req ApprovalRequest) error {
	if a.store == nil {
		return nil
	}
	scope, err := scopeOfAddress(req.Address)
	if err != nil {
		return err
	}
	body, err := encodeRequest(req)
	if err != nil {
		return err
	}
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        event.EventID("approval/request/" + req.ID + "/" + string(req.Status)),
			Scope:     scope,
			Timestamp: a.now().UTC(),
			Type:      ApprovalRecordType,
			BodyLen:   int64(len(body)),
			Summary:   req.ToolName + " " + string(req.Status),
		},
		Body: body,
	}
	if err := a.store.Append(ctx, record); err != nil {
		return fmt.Errorf("approval: persist request %s: %w", req.ID, err)
	}
	return nil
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
	if prior, held := a.requests[req.ID]; held {
		if prior.Status != ApprovalPending {
			return nil
		}
		if req.Status == ApprovalPending {
			return nil
		}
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
// payload and leaves every other scope untouched. An invalid payload, or one
// carrying a request outside the target scope, is refused by name before the
// in-memory book changes.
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
	requests, err := decodeSnapshot(data)
	if err != nil {
		return err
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
	if id == "" {
		id = mintApprovalID()
	}
	digest := ArgsDigest(jsonArgs)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.requests == nil {
		a.requests = map[string]*ApprovalRequest{}
	}
	if a.byKey == nil {
		a.rebuildByKeyLocked()
	}
	if prior := a.lookupScopedLocked(address, tool, digest); prior != nil {
		return cloneRequest(prior), nil
	}
	if existing, held := a.requests[id]; held {
		return nil, fmt.Errorf("approval: request identity %s already names another approval subject", existing.ID)
	}
	nowMs := a.now().UnixMilli()
	req := ApprovalRequest{
		ApprovalSubject:  ApprovalSubject{ID: id, ToolName: tool, ArgsDigest: digest},
		ApprovalEvidence: ApprovalEvidence{ArgsPreview: truncateArgs(string(jsonArgs), 500), RiskLevel: risk, RuleID: rule, Reason: reason},
		ApprovalState:    ApprovalState{CreatedMs: nowMs, ExpiresMs: nowMs + a.ttl.Milliseconds(), Status: ApprovalPending},
		Address:          address,
	}
	if err := a.persistLocked(ctx, req); err != nil {
		return nil, err
	}
	a.requests[id] = &req
	a.byKey[requestKey(address, tool, digest)] = id
	return cloneRequest(&req), nil
}

// resolveHoldRequest answers the standing request of one (address, tool,
// argsDigest) triple, minting and persisting a fresh pending request when none
// exists or only an expired standing request is held. The whole check and mint
// runs under one write lock so concurrent delegated holds share one ticket.
func (a *ApprovalManager) resolveHoldRequest(ctx context.Context, address event.Address, tool string, jsonArgs []byte, risk, rule, reason string) (*ApprovalRequest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(tool) == "" {
		return nil, ErrApprovalToolMissing
	}
	if _, err := scopeOfAddress(address); err != nil {
		return nil, err
	}
	digest := ArgsDigest(jsonArgs)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.requests == nil {
		a.requests = map[string]*ApprovalRequest{}
		a.byKey = map[string]string{}
	}
	nowMs := a.now().UnixMilli()
	if prior := a.lookupScopedLocked(address, tool, digest); prior != nil {
		switch prior.EffectiveStatus(nowMs) {
		case ApprovalPending, ApprovalApproved, ApprovalDenied:
			return cloneRequest(prior), nil
		}
	}
	req := ApprovalRequest{
		ApprovalSubject:  ApprovalSubject{ID: mintApprovalID(), ToolName: tool, ArgsDigest: digest},
		ApprovalEvidence: ApprovalEvidence{ArgsPreview: truncateArgs(string(jsonArgs), 500), RiskLevel: risk, RuleID: rule, Reason: reason},
		ApprovalState:    ApprovalState{CreatedMs: nowMs, ExpiresMs: nowMs + a.ttl.Milliseconds(), Status: ApprovalPending},
		Address:          address,
	}
	if err := a.persistLocked(ctx, req); err != nil {
		return nil, err
	}
	a.requests[req.ID] = &req
	a.byKey[requestKey(address, tool, digest)] = req.ID
	return cloneRequest(&req), nil
}

func truncateArgs(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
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
	a.mu.Lock()
	defer a.mu.Unlock()
	req, held := a.requests[id]
	if !held {
		return nil, ErrApprovalNotFound
	}
	nowMs := a.now().UnixMilli()
	effective := req.EffectiveStatus(nowMs)
	if effective == ApprovalExpired {
		req.Status = ApprovalExpired
		return nil, ErrApprovalExpired
	}
	if req.Status != ApprovalPending {
		if req.Status == status {
			return cloneRequest(req), nil
		}
		return nil, ErrApprovalAlreadyDecided
	}
	updated := *req
	updated.Status = status
	updated.DecidedBy = by
	if err := a.persistLocked(context.Background(), updated); err != nil {
		return nil, err
	}
	req.Status = status
	req.DecidedBy = by
	return cloneRequest(req), nil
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

// grantApproval answers the payload an approved call continues with: a cloned
// meta map carrying approval.id and without the consumed hold marker, so the
// caller-owned map stays unchanged.
func grantApproval(in plugin.CallPayload, approvalID string) plugin.CallPayload {
	meta := make(map[string]string, len(in.Meta)+1)
	for key, value := range in.Meta {
		meta[key] = value
	}
	delete(meta, MetaHoldRequested)
	meta["approval.id"] = approvalID
	in.Meta = meta
	return in
}

// withoutHoldMarker removes a stale hold marker from the payload meta before
// an allowed call proceeds, cloning the map instead of mutating the caller's.
func withoutHoldMarker(in plugin.CallPayload) plugin.CallPayload {
	if in.Meta == nil {
		return in
	}
	if _, present := in.Meta[MetaHoldRequested]; !present {
		return in
	}
	meta := make(map[string]string, len(in.Meta))
	for key, value := range in.Meta {
		meta[key] = value
	}
	delete(meta, MetaHoldRequested)
	in.Meta = meta
	return in
}

// verdictForApproval answers the standard PreHook ruling one resolved request
// produces at nowMs.
func verdictForApproval(in plugin.CallPayload, req *ApprovalRequest, nowMs int64) (plugin.CallPayload, plugin.Verdict, error) {
	switch req.EffectiveStatus(nowMs) {
	case ApprovalApproved:
		return grantApproval(in, req.ID), plugin.Allow(), nil
	case ApprovalDenied:
		return in, plugin.Deny(req.Reason, req.RuleID), nil
	case ApprovalExpired:
		return in, plugin.Deny("approval request expired", "approval.expired"), nil
	case ApprovalPending:
		return in, plugin.Hold(req.Reason, req.RuleID, req.ID), nil
	default:
		return in, plugin.Deny("approval request carries no known status", "approval.error"), nil
	}
}

// PreCall is the standard PreHook[plugin.CallPayload] face of the approval
// book: an approved request allows the call, a denied or expired request denies
// it, a pending request holds it at its approval reference, and a tool listed
// as requiring approval registers a fresh pending request and holds the call.
// A payload carrying MetaHoldRequested "true" asks PreCall to mint or reuse a
// real pending ticket and hold at its reference; once that ticket is approved
// PreCall allows the call with the consumed hold marker removed from a cloned
// meta map.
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
	digest := ArgsDigest(in.Arguments)
	if in.Meta[MetaHoldRequested] == "true" {
		if strings.TrimSpace(in.ToolName) == "" {
			return in, plugin.Deny(ErrApprovalToolMissing.Error(), "approval.error"), ErrApprovalToolMissing
		}
		reason := strings.TrimSpace(in.Meta[MetaHoldReason])
		if reason == "" {
			reason = "call requires approval"
		}
		risk := strings.TrimSpace(in.Meta[MetaHoldRisk])
		if risk == "" {
			risk = "high"
		}
		rule := strings.TrimSpace(in.Meta[MetaHoldRule])
		req, err := a.resolveHoldRequest(ctx, in.Address, in.ToolName, in.Arguments, risk, rule, reason)
		if err != nil {
			return in, plugin.Deny(err.Error(), "approval.error"), err
		}
		return verdictForApproval(in, req, a.now().UnixMilli())
	}
	if existing := a.lookupScoped(in.Address, in.ToolName, digest); existing != nil {
		return verdictForApproval(in, existing, a.now().UnixMilli())
	}
	a.mu.RLock()
	needs := a.required[in.ToolName]
	a.mu.RUnlock()
	if !needs {
		return withoutHoldMarker(in), plugin.Allow(), nil
	}
	req, err := a.RequestIn(ctx, in.Address, "", in.ToolName, in.Arguments, "", "approval.required", "call requires approval")
	if err != nil {
		return in, plugin.Deny(err.Error(), "approval.error"), err
	}
	return in, plugin.Hold(req.Reason, req.RuleID, req.ID), nil
}

// CallHook returns the approval PreCall as a standard plugin.CallHook.
func (a *ApprovalManager) CallHook() plugin.CallHook {
	return plugin.CallHook(func(ctx context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
		return a.PreCall(ctx, in)
	})
}
