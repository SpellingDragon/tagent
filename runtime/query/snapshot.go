package query

import (
	"context"
	"errors"
	"sync"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// Revision is the bounded snapshot revision one read is anchored to. Every list,
// detail and cursor of that read shares it, so paging stays on one stable
// sequence instead of drifting as the underlying sources advance.
type Revision uint64

// Snapshot is one bounded, immutable view of the projection: the revision the
// view was read at and the detail entries it contains.
//
// Every count derived by callers comes from Details rather than pre-aggregated
// totals. When the filtered view cannot fit the single-snapshot budget,
// Truncated names what the budget left out.
type Snapshot struct {
	// Revision is the snapshot revision every detail entry of this view shares.
	Revision Revision
	// Watermarks reports one watermark per source the view read from.
	Watermarks []SourceWatermark
	// Details lists one entry per object in the filtered view.
	Details []Detail
	// Truncated names the part of the filtered view the snapshot budget left
	// out beside the entries held here.
	Truncated SnapshotTruncation
}

// Detail is the projected description of one object: its identity reference and
// its kind-specific state reading.
type Detail struct {
	// Ref names the object this detail describes.
	Ref ObjectRef
	// State is the state of the object as the projection read it.
	State DetailState
}

// DetailState is the state of one object as the projection reads it. Each kind
// populates its own field while the other fields stay zero:
//   - Agent holds the configured, resident and busy readings of an agent
//   - Session holds the execution-slot residency and occupancy of a session site
//   - Decision holds the active decision of an in-flight invocation
//   - Task holds the native status, reflow consumption flag and result event of a task
type DetailState struct {
	// Agent carries the three readings of an agent object, kept apart.
	Agent AgentState
	// Session carries the occupancy reading of a session site.
	Session SessionState
	// Decision carries the decision currently holding the execution slot of an
	// invocation object; the zero value reports no slot held for it.
	Decision event.DecisionID
	// Task carries the single-ledger task reading in its native vocabulary.
	Task TaskState
}

// AgentState is the agent reading of one detail state: the three readings of
// one agent beside each other. They overlap on purpose and are never added
// together into one "running" number.
type AgentState struct {
	// Configured reports whether the runtime configuration names the agent.
	Configured bool
	// Resident reports whether the agent holds a session site.
	Resident bool
	// Busy reports whether the agent currently holds an execution slot.
	Busy bool
}

// SessionState is the session reading of one detail state: the execution slot
// held on the tracked session site.
type SessionState struct {
	// Invocation names the invocation holding the site's execution slot; it is
	// empty when nobody holds the slot.
	Invocation event.InvocationID
	// Decision names the decision holding the site's execution slot; it is
	// empty when nobody holds the slot.
	Decision event.DecisionID
	// Held reports whether anyone holds the site's execution slot at all.
	Held bool
}

// TaskState is the task reading of one detail state: the single-ledger status,
// reflow consumption flag and settled result event identity.
type TaskState struct {
	// Status carries the native status of the task.
	Status task.Status
	// Consumed reports whether the originating session consumed the task's reflow.
	Consumed bool
	// ResultEvent names the result event recorded when the task settled.
	ResultEvent event.EventID
}

// ErrDetailOutsideScope and ErrDetailAbsent are the named refusals of the
// bounded read service beside the cursor refusals already declared.
var (
	// ErrDetailOutsideScope refuses a detail read of an object outside the
	// authorization scope of the read it is presented under.
	ErrDetailOutsideScope = errors.New("query: the object lies outside the authorization scope of the read")
	// ErrDetailAbsent refuses a detail read of an object the bounded snapshot at
	// the presented revision does not hold under the presented filter.
	ErrDetailAbsent = errors.New("query: the bounded snapshot at this revision holds no such object")
)

// DetailSource is the frozen detail source of one reading: the stable identity
// order of the runtime objects beside the snapshot object of one identity,
// materialized one object at a time.
// 红线清单（4 条）：
// MUST 在一次 Freeze 的读数内固定内容，owner 前进不改写已冻结的身份序与明细
// MUST 按需物化单个对象，绝不为服务一页而先物化整个集合
// MUST NOT 以空明细冒充未持有的身份：持有性由具名 bool 回答
// MUST NOT 跨 revision 混用身份序与明细
type DetailSource interface {
	// Order returns a copy of the stable identity order of every object the
	// frozen reading holds: agent, session, invocation, task, and inside one
	// kind by the identity fields of that kind.
	Order() []ObjectRef
	// DetailOf materializes the snapshot object of one identity and reports
	// whether the frozen reading holds that identity at all.
	DetailOf(ref ObjectRef) (Detail, bool)
}

// ReadingSource freezes one immutable reading of the owners alongside the
// per-source watermarks read at that same gathering.
//
// 红线清单（4 条）：
// MUST 一次 Freeze 只取一次读数，明细与水位归属同一个 revision
// MUST 让不可读的源以具名错误拒绝，绝不以空读数或“已追上”冒充可读
// MUST NOT 缓存或重写冻结读数：同一次 Freeze 的结果不被后续读取改写
// MUST NOT 合并多源水位成一个全局位置，也不跨后端计算滞后
type ReadingSource interface {
	// Freeze takes one immutable gathering of the owners and answers with its
	// frozen detail source beside one watermark per source read at that same
	// gathering.
	Freeze(ctx context.Context) (DetailSource, []SourceWatermark, error)
}

// reading is one bounded, immutable reading of the projection.
type reading struct {
	revision   Revision
	watermarks []SourceWatermark
	order      []ObjectRef
	source     DetailSource
}

// Projection is the bounded snapshot service over the read-only inventory: it
// takes one immutable reading of the owners at a time, keeps a bounded window
// of recent readings under monotonically increasing snapshot revisions, and
// serves snapshots, pages and details of those revisions.
type Projection struct {
	mu       sync.Mutex
	src      ReadingSource
	window   int
	budget   Budget
	readings []*reading
	next     Revision
}

// NewProjection returns the bounded snapshot service over one inventory using
// DefaultBudget. A window below one is held at one reading.
func NewProjection(inv *Inventory, window int) *Projection {
	return NewBoundedProjection(NewInventorySource(inv), window, DefaultBudget)
}

// NewBoundedProjection returns the bounded snapshot service over one frozen
// reading source under the single-snapshot budget named. A window below one is
// held at one reading and a Budget with both bounds zero reads the complete
// view.
func NewBoundedProjection(src ReadingSource, window int, budget Budget) *Projection {
	if window < 1 {
		window = 1
	}
	return &Projection{
		src:    src,
		window: window,
		budget: budget,
		next:   1,
	}
}

// read takes one fresh bounded reading of the owners and freezes it as the
// next snapshot revision.
func (p *Projection) read(ctx context.Context) (*reading, error) {
	frozen, watermarks, err := p.src.Freeze(ctx)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	r := &reading{
		revision:   p.next,
		watermarks: cloneWatermarks(watermarks),
		order:      append([]ObjectRef(nil), frozen.Order()...),
		source:     frozen,
	}
	p.next++
	p.readings = append(p.readings, r)
	if len(p.readings) > p.window {
		kept := make([]*reading, p.window)
		copy(kept, p.readings[len(p.readings)-p.window:])
		p.readings = kept
	}
	return r, nil
}

// retained returns the frozen reading one revision describes, or refuses the
// read as ErrCursorWindowExpired once that revision has left the bounded
// window.
func (p *Projection) retained(at Revision) (*reading, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.readings {
		if r.revision == at {
			return r, nil
		}
	}
	return nil, ErrCursorWindowExpired
}

// Snapshot takes one fresh bounded reading and answers with its immutable,
// filtered view beside the cursor bound to it.
func (p *Projection) Snapshot(ctx context.Context, filter ListFilter) (Snapshot, Cursor, error) {
	r, err := p.read(ctx)
	if err != nil {
		return Snapshot{}, Cursor{}, err
	}
	details, trunc := walkBounded(r, filter, p.budget, ObjectRef{}, 0)
	snap := Snapshot{
		Revision:   r.revision,
		Watermarks: cloneWatermarks(r.watermarks),
		Details:    details,
		Truncated:  trunc,
	}
	return snap, mintCursor(r.revision, filter), nil
}

// List serves one page of the filtered detail sequence of the bounded snapshot
// at the presented revision, continued by the presented cursor. A non-positive
// limit returns an empty page, and a limit above the object budget returns
// ErrSnapshotBudgetExceeded.
func (p *Projection) List(at Revision, cursor Cursor, filter ListFilter, after ObjectRef, limit int) ([]Detail, error) {
	r, err := p.retained(at)
	if err != nil {
		return nil, err
	}
	if err := checkBinding(cursor, at, filter); err != nil {
		return nil, err
	}
	if limit < 1 {
		return []Detail{}, nil
	}
	if p.budget.MaxObjects > 0 && limit > p.budget.MaxObjects {
		return nil, ErrSnapshotBudgetExceeded
	}
	page, _ := walkBounded(r, filter, p.budget, after, limit)
	return page, nil
}

// Detail serves one object of the bounded snapshot at the presented revision,
// continued by the presented cursor under the same authorization scope and
// filter the cursor was minted with. An object outside the authorization scope
// is refused as ErrDetailOutsideScope and an object absent from the filtered
// view is refused as ErrDetailAbsent.
func (p *Projection) Detail(at Revision, cursor Cursor, filter ListFilter, ref ObjectRef) (Detail, error) {
	r, err := p.retained(at)
	if err != nil {
		return Detail{}, err
	}
	if err := checkBinding(cursor, at, filter); err != nil {
		return Detail{}, err
	}
	stored, ok := r.source.DetailOf(ref)
	if !ok {
		return Detail{}, ErrDetailAbsent
	}
	if !scopeCovers(filter.Scope, stored.Ref) {
		return Detail{}, ErrDetailOutsideScope
	}
	if !detailAllowed(filter, stored) {
		return Detail{}, ErrDetailAbsent
	}
	return stored, nil
}

// refID is the comparable identity one detail entry merges under across the
// four runtime dimensions: agent by AgentID, session by Address and InstanceID,
// invocation by InvocationID and task by TaskID.
type refID struct {
	kind       ObjectKind
	addr       event.Address
	instance   event.InstanceID
	invocation event.InvocationID
	task       event.TaskID
}

// refIDOf returns the identity one reference names.
func refIDOf(ref ObjectRef) refID {
	id := refID{kind: ref.Kind}
	switch ref.Kind {
	case ObjectAgent:
		id.addr = event.Address{AgentID: ref.Address.AgentID}
	case ObjectSession:
		id.addr = ref.Address
		id.instance = ref.InstanceID
	case ObjectInvocation:
		id.invocation = ref.InvocationID
	case ObjectTask:
		id.task = ref.TaskID
	}
	return id
}

// kindRank orders the four object kinds into one stable sequence.
func kindRank(kind ObjectKind) int {
	switch kind {
	case ObjectAgent:
		return 0
	case ObjectSession:
		return 1
	case ObjectInvocation:
		return 2
	case ObjectTask:
		return 3
	}
	return 4
}

// refIDLess orders two identities into one total order: object kinds first,
// then the identity fields of that kind.
func refIDLess(a, b refID) bool {
	if a.kind != b.kind {
		return kindRank(a.kind) < kindRank(b.kind)
	}
	switch a.kind {
	case ObjectAgent:
		return a.addr.AgentID < b.addr.AgentID
	case ObjectSession:
		return siteLess(a.addr, a.instance, b.addr, b.instance)
	case ObjectInvocation:
		return a.invocation < b.invocation
	case ObjectTask:
		return a.task < b.task
	}
	return false
}

// refLess orders two references by the identities they name.
func refLess(a, b ObjectRef) bool {
	return refIDLess(refIDOf(a), refIDOf(b))
}

// agentDetailOf projects one agent entry into its snapshot object.
func agentDetailOf(entry AgentEntry) Detail {
	return Detail{
		Ref: ObjectRef{Kind: ObjectAgent, Address: event.Address{AgentID: entry.AgentID}},
		State: DetailState{Agent: AgentState{
			Configured: entry.Configured,
			Resident:   entry.Resident,
			Busy:       entry.Busy,
		}},
	}
}

// sessionDetailOf projects one session entry into its snapshot object.
func sessionDetailOf(entry SessionEntry) Detail {
	return Detail{
		Ref: ObjectRef{Kind: ObjectSession, Address: entry.Address, InstanceID: entry.Instance},
		State: DetailState{Session: SessionState{
			Invocation: entry.Invocation,
			Decision:   entry.Decision,
			Held:       entry.Held,
		}},
	}
}

// invocationDetailOf projects one in-flight invocation entry into its snapshot
// object.
func invocationDetailOf(entry InvocationEntry) Detail {
	return Detail{
		Ref:   ObjectRef{Kind: ObjectInvocation, Address: entry.Address, InstanceID: entry.Instance, InvocationID: entry.InvocationID},
		State: DetailState{Decision: entry.Decision},
	}
}

// taskDetailOf projects one single-ledger task entry into its snapshot object.
func taskDetailOf(entry TaskEntry) Detail {
	return Detail{
		Ref: ObjectRef{Kind: ObjectTask, Address: entry.Spec.Source, InstanceID: entry.Spec.InstanceID, TaskID: entry.TaskID},
		State: DetailState{Task: TaskState{
			Status:      entry.Status,
			Consumed:    entry.Consumed,
			ResultEvent: entry.ResultEvent,
		}},
	}
}

// scopeCovers reports whether the authorization scope covers the object the
// reference names. An empty scope and a zero-address object are always refused.
func scopeCovers(scope AuthorizationScope, ref ObjectRef) bool {
	if ref.Address.IsZero() {
		return false
	}
	for _, id := range scope.Agents {
		if id == ref.Address.AgentID {
			return true
		}
	}
	for _, addr := range scope.Sessions {
		if addr == ref.Address {
			return true
		}
	}
	return false
}

// refAllowed reports whether the authorization scope and the reference
// dimensions of the filter keep the object the reference names.
func refAllowed(filter ListFilter, ref ObjectRef) bool {
	if !scopeCovers(filter.Scope, ref) {
		return false
	}
	if len(filter.Agents) > 0 && !agentListed(filter.Agents, ref.Address.AgentID) {
		return false
	}
	if len(filter.Sessions) > 0 && !addressListed(filter.Sessions, ref.Address) {
		return false
	}
	if len(filter.Kinds) > 0 && !kindListed(filter.Kinds, ref.Kind) {
		return false
	}
	return true
}

// statesAllow reports whether the state dimension of the filter keeps one
// detail state.
func statesAllow(filter ListFilter, state DetailState) bool {
	if len(filter.States) == 0 {
		return true
	}
	for _, want := range filter.States {
		if want == state {
			return true
		}
	}
	return false
}

// detailAllowed reports whether the presented filter keeps one detail entry.
func detailAllowed(filter ListFilter, d Detail) bool {
	return refAllowed(filter, d.Ref) && statesAllow(filter, d.State)
}

func agentListed(list []event.AgentID, id event.AgentID) bool {
	for _, want := range list {
		if want == id {
			return true
		}
	}
	return false
}

func addressListed(list []event.Address, addr event.Address) bool {
	for _, want := range list {
		if want == addr {
			return true
		}
	}
	return false
}

func kindListed(list []ObjectKind, kind ObjectKind) bool {
	for _, want := range list {
		if want == kind {
			return true
		}
	}
	return false
}

// walkBounded materializes the bounded filtered view of one frozen reading in
// stable identity order, applying the authorization scope and reference
// dimensions before materializing any object.
func walkBounded(r *reading, filter ListFilter, budget Budget, after ObjectRef, limit int) ([]Detail, SnapshotTruncation) {
	collects := func(ref ObjectRef) bool {
		if refIDOf(after) == (refID{}) {
			return true
		}
		return refLess(after, ref)
	}
	var kept []Detail
	var trunc SnapshotTruncation
	held := 0
	materialized := 0
	bounded := false
	for _, ref := range r.order {
		if !refAllowed(filter, ref) {
			continue
		}
		if limit > 0 && len(kept) >= limit {
			break
		}
		page := collects(ref)
		if bounded {
			if page {
				trunc.OmittedObjects++
			}
			continue
		}
		if budget.MaxObjects > 0 && materialized >= budget.MaxObjects {
			bounded = true
			if page {
				trunc.OmittedObjects++
			}
			continue
		}
		d, ok := r.source.DetailOf(ref)
		if !ok {
			continue
		}
		materialized++
		if !statesAllow(filter, d.State) {
			continue
		}
		size := DetailBytes(d)
		if budget.MaxBytes > 0 && held+size > budget.MaxBytes {
			bounded = true
			if page {
				trunc.OmittedObjects++
			}
			continue
		}
		held += size
		if page {
			kept = append(kept, d)
		}
	}
	return kept, trunc
}

const (
	// wordBytes is the estimated size of one word-sized field.
	wordBytes = 8
	// detailBaseBytes is the fixed base of one snapshot object beside its fields.
	detailBaseBytes = 64
	// fixedFieldWords counts Kind, the three Agent flags, Session.Held, Task.Status and Task.Consumed.
	fixedFieldWords = 7
)

// DetailBytes estimates the number of bytes one snapshot object holds in a
// deterministic way so byte budgets stop at the same boundary on every run.
func DetailBytes(d Detail) int {
	total := detailBaseBytes
	total += len(d.Ref.Address.AgentID) + len(d.Ref.Address.SessionID)
	total += len(d.Ref.InstanceID) + len(d.Ref.InvocationID) + len(d.Ref.TaskID)
	total += len(d.State.Session.Invocation) + len(d.State.Session.Decision)
	total += len(d.State.Decision) + len(d.State.Task.ResultEvent)
	total += fixedFieldWords * wordBytes
	return total
}

// cloneWatermarks copies the per-source watermarks of one reading.
func cloneWatermarks(marks []SourceWatermark) []SourceWatermark {
	return append([]SourceWatermark(nil), marks...)
}
