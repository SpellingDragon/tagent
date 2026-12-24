package query

import (
	"context"
	"errors"
	"testing"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// stubReading is a read port answering the configured agents, sites, tasks and
// optional per-source refusal errors.
type stubReading struct {
	agents    []event.AgentID
	sites     []SiteReading
	tasks     []TaskReading
	agentsErr error
	sitesErr  error
	tasksErr  error
}

// Agents answers the configured agent identities or returns agentsErr.
func (r stubReading) Agents(context.Context) ([]event.AgentID, error) {
	if r.agentsErr != nil {
		return nil, r.agentsErr
	}
	return r.agents, nil
}

// Sites answers the tracked session sites or returns sitesErr.
func (r stubReading) Sites(context.Context) ([]SiteReading, error) {
	if r.sitesErr != nil {
		return nil, r.sitesErr
	}
	return r.sites, nil
}

// Tasks answers the single-ledger task readings or returns tasksErr.
func (r stubReading) Tasks(context.Context) ([]TaskReading, error) {
	if r.tasksErr != nil {
		return nil, r.tasksErr
	}
	return r.tasks, nil
}

// TestInventoryTaskSourceRefusalNamesOnlyTaskDimension pins the named refusal of a task source failure without disturbing the independent dimensions.
//   - the task dimension refuses with a SourceError carrying the source cause
//   - the agent, session and invocation dimensions still answer from their own readings
//   - the total view refuses by name instead of freezing a partial reading
func TestInventoryTaskSourceRefusalNamesOnlyTaskDimension(t *testing.T) {
	inv := NewInventory(stubReading{
		agents: []event.AgentID{"agent-a"},
		sites: []SiteReading{
			{
				Address:    event.Address{AgentID: "agent-a", SessionID: "s1"},
				Instance:   "inst-1",
				Invocation: "inv-1",
				Decision:   "dec-1",
				Held:       true,
			},
		},
		tasksErr: task.ErrSpecMissing,
	})
	ctx := context.Background()
	g := inv.gather(ctx)
	err := g.namedError()
	var source *SourceError
	if !errors.As(err, &source) || source.Dimension != ObjectTask {
		t.Fatalf("task refusal = %v, want a SourceError naming %s", err, ObjectTask)
	}
	if !errors.Is(err, task.ErrSpecMissing) || !errors.Is(err, ErrSourceUnreadable) {
		t.Fatalf("task refusal = %v, want the source cause under ErrSourceUnreadable", err)
	}
	if len(g.agents) != 1 || !g.agents[0].Configured || !g.agents[0].Resident || !g.agents[0].Busy {
		t.Fatalf("agent reading = %+v, want the independent agent answered", g.agents)
	}
	if len(g.sessions) != 1 || !g.sessions[0].Held || g.sessions[0].Invocation != "inv-1" {
		t.Fatalf("session reading = %+v, want the independent session answered", g.sessions)
	}
	if len(g.invocations) != 1 || g.invocations[0].InvocationID != "inv-1" || g.invocations[0].Decision != "dec-1" {
		t.Fatalf("invocation reading = %+v, want the in-flight invocation answered", g.invocations)
	}
	if _, err := inv.View(ctx); !errors.Is(err, task.ErrSpecMissing) || !errors.Is(err, ErrSourceUnreadable) {
		t.Fatalf("total view refusal = %v, want the named refusal instead of a partial view", err)
	}
}

// TestInventorySiteSourceRefusalNamesDependentDimensions pins site read failures against dependent dimensions.
//   - agents, sessions and invocations refuse with a SourceError carrying the site cause
//   - tasks remain readable from their own source
//   - the total view refuses by name instead of freezing a partial reading
func TestInventorySiteSourceRefusalNamesDependentDimensions(t *testing.T) {
	siteErr := errors.New("site store offline")
	inv := NewInventory(stubReading{
		agents: []event.AgentID{"agent-a"},
		tasks: []TaskReading{
			{
				TaskID: "task-1",
				Spec:   task.Spec{TaskID: "task-1", Source: event.Address{AgentID: "agent-a", SessionID: "s1"}, InstanceID: "inst-1"},
				Status: task.StatusRunning,
			},
		},
		sitesErr: siteErr,
	})
	ctx := context.Background()
	g := inv.gather(ctx)
	for _, dim := range []ObjectKind{ObjectAgent, ObjectSession, ObjectInvocation} {
		cause, ok := g.errs[dim]
		if !ok {
			t.Fatalf("%s recorded no refusal", dim)
		}
		err := error(&SourceError{Dimension: dim, Cause: cause})
		var source *SourceError
		if !errors.As(err, &source) || source.Dimension != dim {
			t.Fatalf("%s refusal = %v, want a SourceError naming %s", dim, err, dim)
		}
		if !errors.Is(err, siteErr) || !errors.Is(err, ErrSourceUnreadable) {
			t.Fatalf("%s refusal = %v, want siteErr under ErrSourceUnreadable", dim, err)
		}
	}
	if len(g.tasks) != 1 || g.tasks[0].TaskID != "task-1" {
		t.Fatalf("task reading = %+v, want task unaffected by site failure", g.tasks)
	}
	if _, err := inv.View(ctx); !errors.Is(err, siteErr) || !errors.Is(err, ErrSourceUnreadable) {
		t.Fatalf("total view refusal = %v, want named refusal", err)
	}
}

// TestInventoryAgentSourceRefusalNamesOnlyAgentDimension pins that an agent read failure refuses only the agent dimension and the total view.
func TestInventoryAgentSourceRefusalNamesOnlyAgentDimension(t *testing.T) {
	agentErr := errors.New("agent table offline")
	inv := NewInventory(stubReading{
		agentsErr: agentErr,
		sites: []SiteReading{
			{
				Address:    event.Address{AgentID: "agent-a", SessionID: "s1"},
				Instance:   "inst-1",
				Invocation: "inv-1",
				Decision:   "dec-1",
				Held:       true,
			},
		},
		tasks: []TaskReading{
			{
				TaskID: "task-1",
				Spec:   task.Spec{TaskID: "task-1", Source: event.Address{AgentID: "agent-a", SessionID: "s1"}, InstanceID: "inst-1"},
				Status: task.StatusAccepted,
			},
		},
	})
	ctx := context.Background()
	g := inv.gather(ctx)
	err := g.namedError()
	var source *SourceError
	if !errors.As(err, &source) || source.Dimension != ObjectAgent || !errors.Is(err, agentErr) || !errors.Is(err, ErrSourceUnreadable) {
		t.Fatalf("agent refusal = %v, want SourceError(%s, agentErr)", err, ObjectAgent)
	}
	if len(g.sessions) != 1 || len(g.invocations) != 1 || len(g.tasks) != 1 {
		t.Fatalf("independent dimensions = (%d, %d, %d), want (1, 1, 1)", len(g.sessions), len(g.invocations), len(g.tasks))
	}
	if _, err := inv.View(ctx); !errors.Is(err, agentErr) || !errors.Is(err, ErrSourceUnreadable) {
		t.Fatalf("view refusal = %v, want named refusal", err)
	}
}

// TestInventoryNilReadingRefusesAllDimensions pins that an unwired reading port refuses every dimension by name instead of answering empty slices.
func TestInventoryNilReadingRefusesAllDimensions(t *testing.T) {
	inv := NewInventory(nil)
	ctx := context.Background()
	g := inv.gather(ctx)
	for _, dim := range inventoryDimensions {
		if _, ok := g.errs[dim]; !ok {
			t.Fatalf("%s recorded no refusal on nil reading", dim)
		}
	}
	if _, err := inv.View(ctx); !errors.Is(err, ErrSourceUnreadable) {
		t.Fatalf("view refusal = %v, want ErrSourceUnreadable", err)
	}
}

// TestInventoryProjectsSessionsInvocationsAndSingleLedgerTasks checks the four pure runtime dimensions, deterministic ordering, and immutable view copies.
func TestInventoryProjectsSessionsInvocationsAndSingleLedgerTasks(t *testing.T) {
	addrA := event.Address{AgentID: "agent-a", SessionID: "s1"}
	addrB := event.Address{AgentID: "agent-b", SessionID: "s2"}
	addrC := event.Address{AgentID: "agent-b", SessionID: "s3"}
	inv := NewInventory(stubReading{
		agents: []event.AgentID{"agent-c", "agent-a", "agent-b"},
		sites: []SiteReading{
			{Address: addrC, Instance: "inst-1", Invocation: "", Decision: "dec-no-inv", Held: true},
			{Address: addrB, Instance: "inst-1", Held: false},
			{Address: addrA, Instance: "inst-2", Invocation: "inv-2", Decision: "dec-2", Held: true},
			{Address: addrA, Instance: "inst-1", Invocation: "inv-1", Decision: "dec-1", Held: true},
		},
		tasks: []TaskReading{
			{TaskID: "task-6", Spec: task.Spec{TaskID: "task-6", Source: addrA, InstanceID: "inst-1"}, Status: task.StatusInterrupted, Consumed: false, ResultEvent: "ev-int"},
			{TaskID: "task-5", Spec: task.Spec{TaskID: "task-5", Source: addrA, InstanceID: "inst-1"}, Status: task.StatusCancelled},
			{TaskID: "task-4", Spec: task.Spec{TaskID: "task-4", Source: addrA, InstanceID: "inst-1"}, Status: task.StatusFailed},
			{TaskID: "task-3", Spec: task.Spec{TaskID: "task-3", Source: addrA, InstanceID: "inst-1"}, Status: task.StatusSettled, Consumed: true, ResultEvent: "ev-ok"},
			{TaskID: "task-2", Spec: task.Spec{TaskID: "task-2", Source: addrA, InstanceID: "inst-1"}, Status: task.StatusRunning},
			{TaskID: "task-1", Spec: task.Spec{TaskID: "task-1", Source: addrA, InstanceID: "inst-1"}, Status: task.StatusAccepted},
		},
	})
	view, err := inv.View(context.Background())
	if err != nil {
		t.Fatalf("view: %v", err)
	}
	agents := view.Agents()
	if len(agents) != 3 {
		t.Fatalf("agents = %+v, want 3 entries", agents)
	}
	if agents[0] != (AgentEntry{AgentID: "agent-a", Configured: true, Resident: true, Busy: true}) {
		t.Fatalf("agent-a = %+v, want configured+resident+busy", agents[0])
	}
	if agents[1] != (AgentEntry{AgentID: "agent-b", Configured: true, Resident: true, Busy: true}) {
		t.Fatalf("agent-b = %+v, want configured+resident+busy", agents[1])
	}
	if agents[2] != (AgentEntry{AgentID: "agent-c", Configured: true, Resident: false, Busy: false}) {
		t.Fatalf("agent-c = %+v, want configured only", agents[2])
	}
	sessions := view.Sessions()
	if len(sessions) != 4 || sessions[0].Instance != "inst-1" || sessions[1].Instance != "inst-2" || sessions[2].Held || !sessions[3].Held {
		t.Fatalf("sessions = %+v, want ordered session residency readings", sessions)
	}
	invs := view.Invocations()
	if len(invs) != 2 || invs[0].InvocationID != "inv-1" || invs[1].InvocationID != "inv-2" {
		t.Fatalf("invocations = %+v, want only held sites with non-empty invocation IDs", invs)
	}
	tasks := view.Tasks()
	if len(tasks) != 6 {
		t.Fatalf("tasks = %+v, want 6 single-ledger entries", tasks)
	}
	if tasks[2].Status != task.StatusSettled || !tasks[2].Consumed || tasks[2].ResultEvent != "ev-ok" {
		t.Fatalf("settled task = %+v, want consumed with ev-ok", tasks[2])
	}
	if tasks[5].Status != task.StatusInterrupted || tasks[5].Consumed || tasks[5].ResultEvent != "ev-int" {
		t.Fatalf("interrupted task = %+v, want interrupted with ev-int", tasks[5])
	}
	tasks[0].Status = task.StatusFailed
	if view.Tasks()[0].Status != task.StatusAccepted {
		t.Fatalf("view task mutated through returned slice: %+v", view.Tasks()[0])
	}
}
