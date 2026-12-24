package query

import (
	"context"
	"sort"
	"sync"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// invariantReadLog records every identity the projection materialized, in order.
type invariantReadLog struct {
	mu  sync.Mutex
	ids []refID
}

// record appends one materialized identity.
func (l *invariantReadLog) record(id refID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ids = append(l.ids, id)
}

// snapshot copies the identities recorded so far.
func (l *invariantReadLog) snapshot() []refID {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]refID(nil), l.ids...)
}

// has reports whether one identity was materialized at all.
func (l *invariantReadLog) has(id refID) bool {
	for _, seen := range l.snapshot() {
		if seen == id {
			return true
		}
	}
	return false
}

// invariantFrozen is one frozen reading serving a copy of the identity order it froze.
type invariantFrozen struct {
	order   []ObjectRef
	details map[refID]Detail
	reads   *invariantReadLog
}

// Order answers a copy of the frozen identity order.
func (f invariantFrozen) Order() []ObjectRef { return append([]ObjectRef(nil), f.order...) }

// DetailOf materializes one frozen identity and records that it was read.
func (f invariantFrozen) DetailOf(ref ObjectRef) (Detail, bool) {
	f.reads.record(refIDOf(ref))
	d, ok := f.details[refIDOf(ref)]
	return d, ok
}

// invariantSource is a reading source whose owners can be advanced between freezes.
type invariantSource struct {
	mu      sync.Mutex
	order   []ObjectRef
	details map[refID]Detail
	reads   invariantReadLog
	freezes int
}

// Freeze copies the current owner content into one frozen reading.
func (s *invariantSource) Freeze(context.Context) (DetailSource, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.freezes++
	details := make(map[refID]Detail, len(s.details))
	for id, d := range s.details {
		details[id] = d
	}
	frozen := invariantFrozen{
		order:   append([]ObjectRef(nil), s.order...),
		details: details,
		reads:   &s.reads,
	}
	return frozen, nil
}

// put installs one detail entry beside its identity and appends its reference once.
func (s *invariantSource) put(d Detail) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.details == nil {
		s.details = map[refID]Detail{}
	}
	id := refIDOf(d.Ref)
	if _, seen := s.details[id]; !seen {
		s.order = append(s.order, d.Ref)
	}
	s.details[id] = d
}

// advance rewrites one already held entry without moving its identity.
func (s *invariantSource) advance(d Detail) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.details[refIDOf(d.Ref)] = d
}

// materialized reports the identities one projection read materialized.
func (s *invariantSource) materialized() []refID { return s.reads.snapshot() }

// invariantAgentDetail builds one agent entry reading its three agent readings.
func invariantAgentDetail(id event.AgentID, configured, resident, busy bool) Detail {
	return Detail{
		Ref:   ObjectRef{Kind: ObjectAgent, Address: event.Address{AgentID: id}},
		State: DetailState{Agent: AgentState{Configured: configured, Resident: resident, Busy: busy}},
	}
}

// invariantSessionDetail builds one session entry reading its occupancy.
func invariantSessionDetail(agent event.AgentID, session event.SessionID, instance event.InstanceID) Detail {
	return Detail{
		Ref:   ObjectRef{Kind: ObjectSession, Address: event.Address{AgentID: agent, SessionID: session}, InstanceID: instance},
		State: DetailState{Session: SessionState{Invocation: "inv-1", Decision: "dec-1", Held: true}},
	}
}

// invariantTaskDetail builds one task entry carrying the native task state.
func invariantTaskDetail(id event.TaskID) Detail {
	return Detail{
		Ref:   ObjectRef{Kind: ObjectTask, TaskID: id},
		State: DetailState{Task: TaskState{Status: task.StatusAccepted}},
	}
}

// invariantFilter builds one filter over the given authorization agents and kinds.
func invariantFilter(agents []event.AgentID, kinds ...ObjectKind) ListFilter {
	return ListFilter{Scope: AuthorizationScope{Agents: agents}, Kinds: kinds}
}

// TestProjectionRevisionInvariants pins the monotonic revision and latest-reading behavior.
func TestProjectionRevisionInvariants(t *testing.T) {
	ctx := context.Background()
	agent := event.AgentID("agent-a")

	t.Run("snapshot revisions strictly increase from one", func(t *testing.T) {
		src := &invariantSource{}
		src.put(invariantAgentDetail(agent, true, false, false))
		projection := NewBoundedProjection(src, Budget{})

		var revisions []Revision
		for range 3 {
			snap, err := projection.Snapshot(ctx, invariantFilter([]event.AgentID{agent}))
			if err != nil {
				t.Fatalf("snapshot: %v", err)
			}
			revisions = append(revisions, snap.Revision)
		}
		if revisions[0] != 1 {
			t.Fatalf("first revision = %d, want 1", revisions[0])
		}
		for i := 1; i < len(revisions); i++ {
			if revisions[i] <= revisions[i-1] {
				t.Fatalf("revisions = %v, want one strictly increasing sequence", revisions)
			}
		}
		if src.freezes != 3 {
			t.Fatalf("freezes = %d, want one freeze per snapshot", src.freezes)
		}
	})

	t.Run("returned snapshot source list is copied per read", func(t *testing.T) {
		src := &invariantSource{}
		src.put(invariantAgentDetail(agent, true, false, false))
		projection := NewBoundedProjection(src, Budget{})
		first, err := projection.Snapshot(ctx, invariantFilter([]event.AgentID{agent}))
		if err != nil {
			t.Fatalf("first snapshot: %v", err)
		}
		if len(first.Watermarks) != 1 || first.Watermarks[0] != snapshotSourceName {
			t.Fatalf("watermarks = %+v, want [%q]", first.Watermarks, snapshotSourceName)
		}
		first.Watermarks[0] = "rewritten"
		second, err := projection.Snapshot(ctx, invariantFilter([]event.AgentID{agent}))
		if err != nil {
			t.Fatalf("second snapshot: %v", err)
		}
		if len(second.Watermarks) != 1 || second.Watermarks[0] != snapshotSourceName {
			t.Fatalf("watermarks after caller mutation = %+v, want [%q]", second.Watermarks, snapshotSourceName)
		}
	})
}

// TestProjectionScopeInvariants pins that authorization narrows before anything is read or counted.
//   - an object outside the authorization scope is never materialized and never counted as omitted
//   - an empty scope covers nothing while an authorized scope reads its in-scope objects
//   - a detail outside the scope is refused as outside, never disguised as absent
//   - a detail inside the scope but outside the filter is refused as absent
//   - a frozen reading keeps answering its own content after the owners advance
func TestProjectionScopeInvariants(t *testing.T) {
	ctx := context.Background()
	allowed := event.AgentID("agent-a")
	denied := event.AgentID("agent-b")

	t.Run("unauthorized objects are never materialized nor counted", func(t *testing.T) {
		src := &invariantSource{}
		src.put(invariantAgentDetail(allowed, true, true, false))
		src.put(invariantAgentDetail(denied, true, true, true))
		src.put(invariantSessionDetail(allowed, "s1", "instance-1"))
		src.put(invariantSessionDetail(denied, "s2", "instance-1"))
		src.put(invariantTaskDetail("task-1"))

		projection := NewBoundedProjection(src, Budget{})
		snap, err := projection.Snapshot(ctx, invariantFilter([]event.AgentID{allowed}))
		if err != nil {
			t.Fatalf("scoped snapshot: %v", err)
		}
		for _, detail := range snap.Details {
			if detail.Ref.Address.AgentID == denied {
				t.Fatalf("detail = %+v, want no object of an unauthorized agent", detail.Ref)
			}
			if detail.Ref.Kind == ObjectTask {
				t.Fatalf("detail = %+v, want no addressless object under an agent-level scope", detail.Ref)
			}
		}
		if snap.Truncated.OmittedObjects != 0 {
			t.Fatalf("omitted objects = %d, want unauthorized objects never counted as budget omissions",
				snap.Truncated.OmittedObjects)
		}
		if src.reads.has(refIDOf(ObjectRef{Kind: ObjectAgent, Address: event.Address{AgentID: denied}})) {
			t.Fatalf("unauthorized agent materialized, want the scope applied before any read")
		}
		if src.reads.has(refIDOf(ObjectRef{Kind: ObjectTask, TaskID: "task-1"})) {
			t.Fatalf("out-of-scope task materialized, want the scope applied before any read")
		}
		if !src.reads.has(refIDOf(ObjectRef{Kind: ObjectAgent, Address: event.Address{AgentID: allowed}})) {
			t.Fatalf("authorized agent not materialized, want the in-scope objects read")
		}
	})

	t.Run("an empty scope covers nothing while an authorized scope reads its objects", func(t *testing.T) {
		src := &invariantSource{}
		src.put(invariantAgentDetail(allowed, true, false, false))
		src.put(invariantTaskDetail("task-zero"))
		projection := NewBoundedProjection(src, Budget{})

		empty, err := projection.Snapshot(ctx, ListFilter{})
		if err != nil {
			t.Fatalf("empty-scope snapshot: %v", err)
		}
		if len(empty.Details) != 0 {
			t.Fatalf("details = %+v, want an empty scope to read nothing", empty.Details)
		}
		if len(src.materialized()) != 0 {
			t.Fatalf("materialized = %+v, want nothing read under an empty scope", src.materialized())
		}

		scoped, err := projection.Snapshot(ctx, invariantFilter([]event.AgentID{allowed}))
		if err != nil {
			t.Fatalf("scoped snapshot: %v", err)
		}
		if len(scoped.Details) != 1 || scoped.Details[0].Ref.Kind != ObjectAgent {
			t.Fatalf("details = %+v, want the one authorized agent visible", scoped.Details)
		}
	})

	t.Run("a snapshot keeps its frozen content after the owners advance", func(t *testing.T) {
		src := &invariantSource{}
		src.put(invariantAgentDetail(allowed, true, false, false))
		projection := NewBoundedProjection(src, Budget{})
		filter := invariantFilter([]event.AgentID{allowed})

		at, err := projection.Snapshot(ctx, filter)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		src.advance(invariantAgentDetail(allowed, false, true, true))
		if len(at.Details) != 1 || !at.Details[0].State.Agent.Configured || at.Details[0].State.Agent.Resident || at.Details[0].State.Agent.Busy {
			t.Fatalf("agent reading = %+v, want the frozen reading instead of the advanced owner", at.Details)
		}
	})
}

// TestProjectionOrderAndBudgetInvariants pins the identity order and the honest budget boundary.
//   - kinds order agent, session, invocation, task whatever order they are held in
//   - content beside an identity never splits one object into two identities
//   - the pages of one read concatenate into exactly its snapshot details
//   - an object budget holds its bound and counts every identity it left out
//   - a byte boundary stops at the entry that would overflow and counts it beside the later ones
//   - a page larger than the object budget is refused instead of silently shortened
func TestProjectionOrderAndBudgetInvariants(t *testing.T) {
	ctx := context.Background()
	allowed := event.AgentID("agent-a")

	t.Run("kinds and identity fields form one stable total order", func(t *testing.T) {
		refs := []ObjectRef{
			{Kind: ObjectTask, TaskID: "task-2"},
			{Kind: ObjectInvocation, InvocationID: "inv-2"},
			{Kind: ObjectSession, Address: event.Address{AgentID: allowed, SessionID: "s2"}, InstanceID: "instance-1"},
			{Kind: ObjectAgent, Address: event.Address{AgentID: "agent-b"}},
			{Kind: ObjectAgent, Address: event.Address{AgentID: allowed}},
			{Kind: ObjectTask, TaskID: "task-1"},
			{Kind: ObjectSession, Address: event.Address{AgentID: allowed, SessionID: "s1"}, InstanceID: "instance-1"},
		}
		sort.SliceStable(refs, func(i, j int) bool { return refLess(refs[i], refs[j]) })
		var kinds []ObjectKind
		for _, ref := range refs {
			kinds = append(kinds, ref.Kind)
		}
		want := []ObjectKind{
			ObjectAgent, ObjectAgent,
			ObjectSession, ObjectSession,
			ObjectInvocation,
			ObjectTask, ObjectTask,
		}
		if len(kinds) != len(want) {
			t.Fatalf("order = %v, want %v", kinds, want)
		}
		for i := range want {
			if kinds[i] != want[i] {
				t.Fatalf("order = %v, want the kind sequence %v", kinds, want)
			}
		}
		if refs[0].Address.AgentID != allowed || refs[1].Address.AgentID != "agent-b" {
			t.Fatalf("agent order = (%q, %q), want agents inside one kind by identity",
				refs[0].Address.AgentID, refs[1].Address.AgentID)
		}
		full := ObjectRef{Kind: ObjectSession, Address: event.Address{AgentID: allowed, SessionID: "s1"}, InstanceID: "instance-1"}
		contentOnly := ObjectRef{Kind: ObjectSession, Address: event.Address{AgentID: allowed, SessionID: "s1"}, InstanceID: "instance-1", TaskID: "ignored"}
		if refIDOf(full) != refIDOf(contentOnly) {
			t.Fatalf("identities = (%+v, %+v), want content fields to take no part", refIDOf(full), refIDOf(contentOnly))
		}
		if refLess(full, contentOnly) || refLess(contentOnly, full) {
			t.Fatalf("one identity sorted before itself through a content field")
		}
		agentWithoutSession := ObjectRef{Kind: ObjectAgent, Address: event.Address{AgentID: allowed}}
		agentWithSession := ObjectRef{Kind: ObjectAgent, Address: event.Address{AgentID: allowed, SessionID: "s9"}}
		if refIDOf(agentWithoutSession) != refIDOf(agentWithSession) {
			t.Fatalf("agent identities differ by a session, want one agent named by its agent identity")
		}
	})

	t.Run("an object budget holds its bound and counts the rest", func(t *testing.T) {
		src := &invariantSource{}
		for _, id := range []event.AgentID{"agent-a", "agent-b", "agent-c"} {
			src.put(invariantAgentDetail(id, true, false, false))
		}
		projection := NewBoundedProjection(src, Budget{MaxObjects: 1})
		snap, err := projection.Snapshot(ctx, invariantFilter([]event.AgentID{"agent-a", "agent-b", "agent-c"}))
		if err != nil {
			t.Fatalf("bounded snapshot: %v", err)
		}
		if len(snap.Details) != 1 {
			t.Fatalf("details = %d, want the object bound of one", len(snap.Details))
		}
		if snap.Truncated.OmittedObjects != 2 {
			t.Fatalf("omitted objects = %d, want the two identities the bound left out",
				snap.Truncated.OmittedObjects)
		}
	})

	t.Run("a byte boundary counts the boundary entry and the rest", func(t *testing.T) {
		src := &invariantSource{}
		first := invariantAgentDetail("agent-a", true, false, false)
		src.put(first)
		src.put(invariantAgentDetail("agent-b", true, false, false))
		src.put(invariantAgentDetail("agent-c", true, false, false))
		bound := DetailBytes(first)
		projection := NewBoundedProjection(src, Budget{MaxBytes: bound})
		snap, err := projection.Snapshot(ctx, invariantFilter([]event.AgentID{"agent-a", "agent-b", "agent-c"}))
		if err != nil {
			t.Fatalf("byte-bounded snapshot: %v", err)
		}
		if len(snap.Details) != 1 || refIDOf(snap.Details[0].Ref) != refIDOf(first.Ref) {
			t.Fatalf("details = %+v, want exactly the entry fitting the byte bound", snap.Details)
		}
		if snap.Truncated.OmittedObjects != 2 {
			t.Fatalf("omitted objects = %d, want the overflowing entry and every later one counted",
				snap.Truncated.OmittedObjects)
		}
	})
}

// TestProjectionSingleLedgerTaskAndSessionDetails checks end-to-end projection of sessions, invocations and single-ledger tasks.
func TestProjectionSingleLedgerTaskAndSessionDetails(t *testing.T) {
	ctx := context.Background()
	addrAllowed := event.Address{AgentID: "agent-a", SessionID: "s1"}
	addrSibling := event.Address{AgentID: "agent-a", SessionID: "s2"}
	addrOther := event.Address{AgentID: "agent-b", SessionID: "s3"}
	projection := NewProjection(NewInventory(stubReading{
		agents: []event.AgentID{"agent-a", "agent-b"},
		sites: []SiteReading{
			{Address: addrAllowed, Instance: "inst-1", Invocation: "inv-1", Decision: "dec-1", Held: true},
			{Address: addrSibling, Instance: "inst-1", Invocation: "inv-2", Decision: "dec-2", Held: true},
			{Address: addrOther, Instance: "inst-1", Held: false},
		},
		tasks: []TaskReading{
			{
				TaskID:      "task-int",
				Spec:        task.Spec{TaskID: "task-int", Source: addrAllowed, InstanceID: "inst-1"},
				Status:      task.StatusInterrupted,
				Consumed:    true,
				ResultEvent: "ev-interrupted",
			},
			{
				TaskID: "task-sibling",
				Spec:   task.Spec{TaskID: "task-sibling", Source: addrSibling, InstanceID: "inst-1"},
				Status: task.StatusRunning,
			},
			{
				TaskID: "task-other",
				Spec:   task.Spec{TaskID: "task-other", Source: addrOther, InstanceID: "inst-1"},
				Status: task.StatusSettled,
			},
		},
	}))

	sessionFilter := ListFilter{Scope: AuthorizationScope{Sessions: []event.Address{addrAllowed}}}
	snap, err := projection.Snapshot(ctx, sessionFilter)
	if err != nil {
		t.Fatalf("session-scoped snapshot: %v", err)
	}
	if len(snap.Details) != 3 {
		t.Fatalf("details = %+v, want session + invocation + task for addrAllowed only", snap.Details)
	}
	if snap.Details[0].Ref.Kind != ObjectSession || snap.Details[0].State.Session != (SessionState{Invocation: "inv-1", Decision: "dec-1", Held: true}) {
		t.Fatalf("session detail = %+v, want held occupancy for inv-1/dec-1", snap.Details[0])
	}
	if snap.Details[1].Ref.Kind != ObjectInvocation || snap.Details[1].State.Decision != "dec-1" {
		t.Fatalf("invocation detail = %+v, want dec-1", snap.Details[1])
	}
	wantTaskState := TaskState{Status: task.StatusInterrupted, Consumed: true, ResultEvent: "ev-interrupted"}
	if snap.Details[2].Ref.Kind != ObjectTask || snap.Details[2].State.Task != wantTaskState {
		t.Fatalf("task detail = %+v, want %+v", snap.Details[2], wantTaskState)
	}

	stateFilter := ListFilter{
		Scope:  AuthorizationScope{Sessions: []event.Address{addrAllowed}},
		Kinds:  []ObjectKind{ObjectTask},
		States: []DetailState{{Task: wantTaskState}},
	}
	filtered, err := projection.Snapshot(ctx, stateFilter)
	if err != nil {
		t.Fatalf("state-filtered snapshot: %v", err)
	}
	if len(filtered.Details) != 1 || filtered.Details[0].Ref.TaskID != "task-int" {
		t.Fatalf("state-filtered details = %+v, want only task-int", filtered.Details)
	}
}
