package query

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// AgentEntry is one agent's runtime reading, with its three readings kept
// apart: one agent may be configured, resident and busy all at once, and the
// three flags describe that from three angles instead of collapsing into one
// state.
type AgentEntry struct {
	// AgentID names the agent the entry describes.
	AgentID event.AgentID
	// Configured reports whether the runtime configuration names this agent.
	Configured bool
	// Resident reports whether this agent holds a session site.
	Resident bool
	// Busy reports whether this agent currently holds an execution slot.
	Busy bool
}

// SessionEntry is one session site's residency and occupancy reading.
type SessionEntry struct {
	// Address is the explicit agent session the site serves.
	Address event.Address
	// Instance is the runtime instance that owns the site.
	Instance event.InstanceID
	// Invocation names the invocation holding the site's execution slot; it is
	// empty when nobody holds the slot.
	Invocation event.InvocationID
	// Decision names the decision holding the site's execution slot; it is
	// empty when nobody holds the slot.
	Decision event.DecisionID
	// Held reports whether anyone holds the site's execution slot at all.
	Held bool
}

// InvocationEntry is one in-flight invocation currently holding a session
// site's execution slot.
type InvocationEntry struct {
	// InvocationID names the responsibility range holding the execution slot.
	InvocationID event.InvocationID
	// Address is the agent session the invocation runs in.
	Address event.Address
	// Instance is the runtime instance the invocation runs in.
	Instance event.InstanceID
	// Decision is the decision currently holding the site's execution slot for
	// this invocation.
	Decision event.DecisionID
}

// TaskEntry is one single-ledger task's declaration, status, reflow consumption
// flag and settled result event identity.
type TaskEntry struct {
	// TaskID names the task the entry describes.
	TaskID event.TaskID
	// Spec is the admission declaration of the task.
	Spec task.Spec
	// Status is the status the task currently stands in.
	Status task.Status
	// Consumed reports whether the originating session consumed the task's reflow.
	Consumed bool
	// ResultEvent names the result event recorded when the task settled.
	ResultEvent event.EventID
}

// ErrSourceUnreadable reports an inventory read whose source could not be read,
// so the dimension it feeds cannot be answered.
var ErrSourceUnreadable = errors.New("query: an inventory source could not be read")

// SourceError names the dimension one inventory read cannot answer beside the
// cause its source reported, so a storage failure is told apart from an empty
// runtime.
type SourceError struct {
	// Dimension names the dimension whose detail cannot be answered.
	Dimension ObjectKind
	// Cause is the error the source itself reported.
	Cause error
}

// Error reports the unreadable dimension beside the cause.
func (e *SourceError) Error() string {
	return fmt.Sprintf("query: the %s dimension cannot be read: %v", e.Dimension, e.Cause)
}

// Unwrap returns the cause the source reported, so callers match it with
// errors.Is or errors.As and still read the named dimension above it.
func (e *SourceError) Unwrap() error {
	return e.Cause
}

// Is reports that every source error answers for ErrSourceUnreadable beside its
// own cause.
func (e *SourceError) Is(target error) bool {
	return target == ErrSourceUnreadable
}

// Inventory is the read-only runtime inventory over agents, sessions,
// invocations and tasks gathered through Reading. One view reads every
// dimension from one gathering, and an unreadable source is refused by name
// under every dimension it affects instead of being answered as empty detail.
type Inventory struct {
	reads Reading
}

// NewInventory returns a runtime inventory over the read port given.
func NewInventory(reads Reading) *Inventory {
	return &Inventory{reads: reads}
}

// View reads the runtime dimensions in one gathering and returns the immutable
// total view of the runtime. A source that cannot be read refuses the whole
// view by name instead of answering a partial view as a normal one.
func (inv *Inventory) View(ctx context.Context) (InventoryView, error) {
	g := inv.gather(ctx)
	if err := g.namedError(); err != nil {
		return InventoryView{}, err
	}
	return g.view(), nil
}

// Agents reads the agent dimension alone and returns one entry per agent
// identity with its three readings kept apart.
func (inv *Inventory) Agents(ctx context.Context) ([]AgentEntry, error) {
	g := inv.gather(ctx)
	if cause, ok := g.errs[ObjectAgent]; ok {
		return nil, &SourceError{Dimension: ObjectAgent, Cause: cause}
	}
	return g.agents, nil
}

// Sessions reads the session dimension alone and returns one entry per session
// site.
func (inv *Inventory) Sessions(ctx context.Context) ([]SessionEntry, error) {
	g := inv.gather(ctx)
	if cause, ok := g.errs[ObjectSession]; ok {
		return nil, &SourceError{Dimension: ObjectSession, Cause: cause}
	}
	return g.sessions, nil
}

// Invocations reads the invocation dimension alone and returns one entry per
// in-flight invocation holding a site's execution slot.
func (inv *Inventory) Invocations(ctx context.Context) ([]InvocationEntry, error) {
	g := inv.gather(ctx)
	if cause, ok := g.errs[ObjectInvocation]; ok {
		return nil, &SourceError{Dimension: ObjectInvocation, Cause: cause}
	}
	return g.invocations, nil
}

// Tasks reads the task dimension alone and returns one entry per task.
func (inv *Inventory) Tasks(ctx context.Context) ([]TaskEntry, error) {
	g := inv.gather(ctx)
	if cause, ok := g.errs[ObjectTask]; ok {
		return nil, &SourceError{Dimension: ObjectTask, Cause: cause}
	}
	return g.tasks, nil
}

// InventoryView is one immutable total view of the runtime over its four
// dimensions. Every slice accessor returns a copy, so writes through a returned
// slice reach neither this view nor any later read of it.
type InventoryView struct {
	agents      []AgentEntry
	sessions    []SessionEntry
	invocations []InvocationEntry
	tasks       []TaskEntry
}

// Agents returns a copy of the agent detail of this view.
func (v InventoryView) Agents() []AgentEntry {
	return append([]AgentEntry(nil), v.agents...)
}

// Sessions returns a copy of the session detail of this view.
func (v InventoryView) Sessions() []SessionEntry {
	return append([]SessionEntry(nil), v.sessions...)
}

// Invocations returns a copy of the invocation detail of this view.
func (v InventoryView) Invocations() []InvocationEntry {
	return append([]InvocationEntry(nil), v.invocations...)
}

// Tasks returns a copy of the task detail of this view.
func (v InventoryView) Tasks() []TaskEntry {
	return append([]TaskEntry(nil), v.tasks...)
}

// inventoryDimensions fixes the order affected dimensions are named in when a
// read fails on more than one of them.
var inventoryDimensions = []ObjectKind{ObjectAgent, ObjectSession, ObjectInvocation, ObjectTask}

// gathering is one read pass over the owners: every source answers once and
// every dimension is projected from those answers.
type gathering struct {
	sites       []SiteReading
	agents      []AgentEntry
	sessions    []SessionEntry
	invocations []InvocationEntry
	tasks       []TaskEntry
	errs        map[ObjectKind]error
}

// fail records one source failure under every dimension it makes unreadable,
// keeping the first cause seen for a dimension.
func (g *gathering) fail(err error, dims ...ObjectKind) {
	for _, dim := range dims {
		if _, seen := g.errs[dim]; !seen {
			g.errs[dim] = err
		}
	}
}

// namedError returns the named refusal of the affected dimensions in the fixed
// dimension order, or nil when every source answered.
func (g *gathering) namedError() error {
	var named []error
	for _, dim := range inventoryDimensions {
		if cause, ok := g.errs[dim]; ok {
			named = append(named, &SourceError{Dimension: dim, Cause: cause})
		}
	}
	switch len(named) {
	case 0:
		return nil
	case 1:
		return named[0]
	default:
		return errors.Join(named...)
	}
}

// view returns the immutable total view over the gathered detail.
func (g *gathering) view() InventoryView {
	return InventoryView{
		agents:      g.agents,
		sessions:    g.sessions,
		invocations: g.invocations,
		tasks:       g.tasks,
	}
}

// gather reads every source once and projects the four dimensions from those
// answers.
func (inv *Inventory) gather(ctx context.Context) *gathering {
	g := &gathering{errs: map[ObjectKind]error{}}
	if inv.reads == nil {
		g.fail(ErrSourceUnreadable, inventoryDimensions...)
		return g
	}
	inv.readSites(ctx, g)
	inv.readAgents(ctx, g)
	inv.readTasks(ctx, g)
	inv.readInvocations(g)
	return g
}

// readSites reads the tracked session sites and projects the session dimension.
func (inv *Inventory) readSites(ctx context.Context, g *gathering) {
	sites, err := inv.reads.Sites(ctx)
	if err != nil {
		g.fail(err, ObjectAgent, ObjectSession, ObjectInvocation)
		return
	}
	for _, site := range sites {
		g.sites = append(g.sites, site)
		g.sessions = append(g.sessions, SessionEntry{
			Address:    site.Address,
			Instance:   site.Instance,
			Invocation: site.Invocation,
			Decision:   site.Decision,
			Held:       site.Held,
		})
	}
	sort.Slice(g.sites, func(i, j int) bool {
		return siteLess(g.sites[i].Address, g.sites[i].Instance, g.sites[j].Address, g.sites[j].Instance)
	})
	sort.Slice(g.sessions, func(i, j int) bool {
		return siteLess(g.sessions[i].Address, g.sessions[i].Instance, g.sessions[j].Address, g.sessions[j].Instance)
	})
}

// siteLess orders two sites by address and instance.
func siteLess(aAddr event.Address, aInstance event.InstanceID, bAddr event.Address, bInstance event.InstanceID) bool {
	if aAddr.AgentID != bAddr.AgentID {
		return aAddr.AgentID < bAddr.AgentID
	}
	if aAddr.SessionID != bAddr.SessionID {
		return aAddr.SessionID < bAddr.SessionID
	}
	return aInstance < bInstance
}

// readAgents projects the agent dimension from configured agents, resident
// sites and held execution slots while keeping the three readings apart.
func (inv *Inventory) readAgents(ctx context.Context, g *gathering) {
	configured, err := inv.reads.Agents(ctx)
	if err != nil {
		g.fail(err, ObjectAgent)
		return
	}
	byAgent := map[event.AgentID]*AgentEntry{}
	agent := func(id event.AgentID) *AgentEntry {
		if entry, ok := byAgent[id]; ok {
			return entry
		}
		entry := &AgentEntry{AgentID: id}
		byAgent[id] = entry
		return entry
	}
	for _, id := range configured {
		agent(id).Configured = true
	}
	for _, site := range g.sites {
		entry := agent(site.Address.AgentID)
		entry.Resident = true
		if site.Held {
			entry.Busy = true
		}
	}
	for _, entry := range byAgent {
		g.agents = append(g.agents, *entry)
	}
	sort.Slice(g.agents, func(i, j int) bool {
		return g.agents[i].AgentID < g.agents[j].AgentID
	})
}

// readTasks projects the task dimension from the single-ledger task owner in
// deterministic order.
func (inv *Inventory) readTasks(ctx context.Context, g *gathering) {
	readings, err := inv.reads.Tasks(ctx)
	if err != nil {
		g.fail(err, ObjectTask)
		return
	}
	for _, reading := range readings {
		g.tasks = append(g.tasks, TaskEntry{
			TaskID:      reading.TaskID,
			Spec:        reading.Spec,
			Status:      reading.Status,
			Consumed:    reading.Consumed,
			ResultEvent: reading.ResultEvent,
		})
	}
	sort.Slice(g.tasks, func(i, j int) bool {
		if g.tasks[i].TaskID != g.tasks[j].TaskID {
			return g.tasks[i].TaskID < g.tasks[j].TaskID
		}
		return siteLess(g.tasks[i].Spec.Source, g.tasks[i].Spec.InstanceID, g.tasks[j].Spec.Source, g.tasks[j].Spec.InstanceID)
	})
}

// readInvocations projects in-flight invocations from sites whose execution
// slot is held with a non-empty invocation identity.
func (inv *Inventory) readInvocations(g *gathering) {
	seen := map[event.InvocationID]bool{}
	for _, site := range g.sites {
		if !site.Held || site.Invocation == "" || seen[site.Invocation] {
			continue
		}
		seen[site.Invocation] = true
		g.invocations = append(g.invocations, InvocationEntry{
			InvocationID: site.Invocation,
			Address:      site.Address,
			Instance:     site.Instance,
			Decision:     site.Decision,
		})
	}
	sort.Slice(g.invocations, func(i, j int) bool {
		return g.invocations[i].InvocationID < g.invocations[j].InvocationID
	})
}

// NewInventorySource returns the production reading source of the projection:
// one gathering of the inventory per freeze.
func NewInventorySource(inv *Inventory) ReadingSource {
	return inventorySource{inv: inv}
}

// inventorySource freezes one gathering of the inventory dimensions and records
// nothing of its own.
type inventorySource struct {
	inv *Inventory
}

// Freeze takes one gathering of the owners and freezes it as the detail source
// of that reading beside the per-source watermark.
func (s inventorySource) Freeze(ctx context.Context) (DetailSource, []SourceWatermark, error) {
	view, err := s.inv.View(ctx)
	if err != nil {
		return nil, nil, err
	}
	return freezeView(view), []SourceWatermark{{
		Source:   "assembly-memory",
		LagState: WatermarkLagUnknown,
	}}, nil
}

// viewDetailSource is one frozen inventory view served one snapshot object at
// a time.
type viewDetailSource struct {
	order   []ObjectRef
	entries map[refID]func() Detail
}

// freezeView freezes one inventory view into its detail source ordered by the
// stable identity order of the four runtime dimensions.
func freezeView(view InventoryView) *viewDetailSource {
	src := &viewDetailSource{entries: map[refID]func() Detail{}}
	refs := map[refID]ObjectRef{}
	add := func(ref ObjectRef, project func() Detail) {
		id := refIDOf(ref)
		src.entries[id] = project
		refs[id] = ref
	}
	for _, entry := range view.Agents() {
		entry := entry
		ref := ObjectRef{Kind: ObjectAgent, Address: event.Address{AgentID: entry.AgentID}}
		add(ref, func() Detail { return agentDetailOf(entry) })
	}
	for _, entry := range view.Sessions() {
		entry := entry
		ref := ObjectRef{Kind: ObjectSession, Address: entry.Address, InstanceID: entry.Instance}
		add(ref, func() Detail { return sessionDetailOf(entry) })
	}
	for _, entry := range view.Invocations() {
		entry := entry
		ref := ObjectRef{Kind: ObjectInvocation, Address: entry.Address, InstanceID: entry.Instance, InvocationID: entry.InvocationID}
		add(ref, func() Detail { return invocationDetailOf(entry) })
	}
	for _, entry := range view.Tasks() {
		entry := entry
		ref := ObjectRef{Kind: ObjectTask, Address: entry.Spec.Source, InstanceID: entry.Spec.InstanceID, TaskID: entry.TaskID}
		add(ref, func() Detail { return taskDetailOf(entry) })
	}
	src.order = make([]ObjectRef, 0, len(refs))
	for _, ref := range refs {
		src.order = append(src.order, ref)
	}
	sort.Slice(src.order, func(i, j int) bool { return refLess(src.order[i], src.order[j]) })
	return src
}

// Order returns a copy of the stable identity order of every object the frozen
// reading holds.
func (s *viewDetailSource) Order() []ObjectRef {
	return append([]ObjectRef(nil), s.order...)
}

// DetailOf materializes the snapshot object of one identity and reports
// whether the frozen reading holds that identity.
func (s *viewDetailSource) DetailOf(ref ObjectRef) (Detail, bool) {
	project, ok := s.entries[refIDOf(ref)]
	if !ok {
		return Detail{}, false
	}
	return project(), true
}
