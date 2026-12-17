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
// StatefulConsumer snapshot/restore contract.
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

// keyOf builds the lookup identity one tool and argument digest pair answers
// under.
func keyOf(tool, digest string) string { return tool + "\x00" + digest }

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
// every stored request from the framework scope.
func (a *ApprovalManager) BindStore(ctx context.Context, store durable.FactStore) error {
	if a == nil || store == nil {
		return nil
	}
	records, err := store.Scan(ctx, durable.ScanQuery{Scope: durable.Framework(), Types: []string{ApprovalRecordType}})
	if err != nil {
		return fmt.Errorf("approval: load requests: %w", err)
	}
	a.mu.Lock()
	a.store = store
	a.mu.Unlock()
	for _, record := range records {
		fact := plugin.CommittedFact{
			ID: record.Header.ID, Seq: record.Header.Seq, Timestamp: record.Header.Timestamp,
			Type: record.Header.Type, Summary: record.Header.Summary, Meta: record.Header.Meta, Body: record.Body,
		}
		if err := a.Apply(ctx, event.Address{}, fact); err != nil {
			return err
		}
	}
	return nil
}

// persistLocked writes one request record to the attached store. The caller
// holds the write lock.
func (a *ApprovalManager) persistLocked(ctx context.Context, req ApprovalRequest) error {
	if a.store == nil {
		return nil
	}
	body, err := encodeRequest(req)
	if err != nil {
		return err
	}
	record := durable.FactRecord{
		Header: durable.FactHeader{
			ID:        event.EventID("approval/request/" + req.ID + "/" + string(req.Status)),
			Scope:     durable.Framework(),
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

// Apply folds one committed approval record into the book.
func (a *ApprovalManager) Apply(ctx context.Context, scope event.Address, record plugin.CommittedFact) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a == nil || record.Type != ApprovalRecordType {
		return nil
	}
	_ = scope
	req, err := decodeRequest(record.Body)
	if err != nil {
		return fmt.Errorf("approval: decode record %s: %w", record.ID, err)
	}
	if req.ID == "" {
		return ErrApprovalIdentityMissing
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.requests == nil {
		a.requests = map[string]*ApprovalRequest{}
		a.byKey = map[string]string{}
	}
	if prior, held := a.requests[req.ID]; held {
		if prior.Status != ApprovalPending && req.Status == ApprovalPending {
			return nil
		}
	}
	dup := req
	a.requests[req.ID] = &dup
	if req.ToolName != "" && req.ArgsDigest != "" {
		a.byKey[keyOf(req.ToolName, req.ArgsDigest)] = req.ID
	}
	return nil
}

// Snapshot states the approval requests in scope as explicit JSON. An empty
// book answers {"requests":[]}, never null.
func (a *ApprovalManager) Snapshot(ctx context.Context, scope event.Address) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a == nil {
		return []byte(`{"requests":[]}`), nil
	}
	a.mu.RLock()
	now := a.now().UnixMilli()
	out := make([]ApprovalRequest, 0, len(a.requests))
	for _, req := range a.requests {
		if scope.IsComplete() && req.Address != scope {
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
// payload. The zero address replaces every request.
func (a *ApprovalManager) Restore(ctx context.Context, scope event.Address, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a == nil {
		return nil
	}
	requests, err := decodeSnapshot(data)
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(requests))
	for _, req := range requests {
		if req.ID == "" {
			return ErrApprovalIdentityMissing
		}
		if seen[req.ID] {
			return fmt.Errorf("approval: snapshot states request %s twice", req.ID)
		}
		seen[req.ID] = true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.requests == nil {
		a.requests = map[string]*ApprovalRequest{}
		a.byKey = map[string]string{}
	}
	for id, req := range a.requests {
		if !scope.IsComplete() || req.Address == scope {
			delete(a.requests, id)
			if req.ToolName != "" && req.ArgsDigest != "" {
				delete(a.byKey, keyOf(req.ToolName, req.ArgsDigest))
			}
		}
	}
	for _, req := range requests {
		if scope.IsComplete() && req.Address != scope {
			continue
		}
		dup := req
		a.requests[req.ID] = &dup
		if dup.ToolName != "" && dup.ArgsDigest != "" {
			a.byKey[keyOf(dup.ToolName, dup.ArgsDigest)] = dup.ID
		}
	}
	return nil
}

// Request registers one pending approval request under id (minted when empty)
// and persists it. A repeat of (tool, argsDigest) returns the standing request.
func (a *ApprovalManager) Request(ctx context.Context, id, tool string, jsonArgs []byte, risk, rule, reason string) (*ApprovalRequest, error) {
	return a.RequestIn(ctx, event.Address{}, id, tool, jsonArgs, risk, rule, reason)
}

// RequestIn registers one pending approval request carried by the named
// session address, so a scoped snapshot or restore addresses that session's
// requests.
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
	if id == "" {
		id = mintApprovalID()
	}
	digest := ArgsDigest(jsonArgs)
	a.mu.Lock()
	defer a.mu.Unlock()
	if priorID, held := a.byKey[keyOf(tool, digest)]; held {
		if prior, ok := a.requests[priorID]; ok {
			return cloneRequest(prior), nil
		}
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
	a.byKey[keyOf(tool, digest)] = id
	return cloneRequest(&req), nil
}

func truncateArgs(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// Decide records the ruling of one approval request and persists it.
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
	req.Status = status
	req.DecidedBy = by
	if err := a.persistLocked(context.Background(), *req); err != nil {
		req.Status = ApprovalPending
		req.DecidedBy = ""
		return nil, err
	}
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
	id, held := a.byKey[keyOf(tool, argsDigest)]
	if !held {
		return nil
	}
	req, ok := a.requests[id]
	if !ok {
		return nil
	}
	dup := *req
	dup.Status = dup.EffectiveStatus(a.now().UnixMilli())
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

// PreCall is the standard PreHook[plugin.CallPayload] face of the approval
// book: an approved request allows the call, a denied or expired request denies
// it, a pending request holds it at its approval reference, and a tool listed
// as requiring approval registers a fresh pending request and holds the call.
func (a *ApprovalManager) PreCall(ctx context.Context, in plugin.CallPayload) (plugin.CallPayload, plugin.Verdict, error) {
	if err := ctx.Err(); err != nil {
		return in, plugin.Deny(err.Error(), "error"), err
	}
	if a == nil {
		return in, plugin.Allow(), nil
	}
	digest := ArgsDigest(in.Arguments)
	if existing := a.Lookup(in.ToolName, digest); existing != nil {
		switch existing.Status {
		case ApprovalApproved:
			if in.Meta == nil {
				in.Meta = map[string]string{}
			}
			in.Meta["approval.id"] = existing.ID
			return in, plugin.Allow(), nil
		case ApprovalDenied:
			return in, plugin.Deny(existing.Reason, existing.RuleID), nil
		case ApprovalExpired:
			return in, plugin.Deny("approval request expired", "approval.expired"), nil
		case ApprovalPending:
			return in, plugin.Hold(existing.Reason, existing.RuleID, existing.ID), nil
		}
	}
	a.mu.RLock()
	needs := a.required[in.ToolName]
	a.mu.RUnlock()
	if !needs {
		return in, plugin.Allow(), nil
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
