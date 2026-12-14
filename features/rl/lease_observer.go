package rl

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
)

// ErrLeaseStaleReplacement reports a model configuration change that starts from
// a version the lease does not hold: a move judged against an older version is
// refused by name rather than applied on top of the version in effect.
var ErrLeaseStaleReplacement = errors.New("rl: the model configuration change starts from a version the lease does not hold")

// ErrLeaseObserverLookupMissing reports a lease observer built beside no fact
// lookup: the observer reads the change it applies back from the chain, and an
// unreachable chain is refused rather than read as no move.
var ErrLeaseObserverLookupMissing = errors.New("rl: the model lease observer was built beside no fact lookup")

// 契约: docs/wiki/rl/rl-architecture.md#swappable-model
//
// LeaseObserver is the event-driven replacement consumer of one agent's model
// lease. It observes the facts the agent's own pipeline commits, reads back the
// one a commit identity names, and applies the model dimension of a
// configuration change to the lease it serves: the rebuild, the publication and
// the installation run in the lease's existing order, so a refused rebuild or a
// refused publication installs no version and leaves the version in effect
// untouched.
//
// The observer serves the fact-to-observation port exactly as the reflection
// driver does: one committed fact in, one read-only observation out. A fact of
// another type, another dimension, another owner or another stated result is not
// the observation this instance serves and is passed over.
type LeaseObserver struct {
	agent   event.AgentID
	lease   *ModelLease
	lookup  plugin.FactLookup
	rebuild func(version string) (model.Model, error)
	publish func(ModelIdentity, model.Model) error
}

var (
	_ plugin.Instance           = (*LeaseObserver)(nil)
	_ plugin.PostCommitObserver = (*LeaseObserver)(nil)
)

// NewLeaseObserver returns the replacement consumer of one agent's lease: the
// fact lookup that reads a committed model change back, the rebuild that
// produces the requested version and the publication entry that accepts the
// rebuilt model beside the version in effect.
func NewLeaseObserver(agent event.AgentID, lease *ModelLease, lookup plugin.FactLookup, rebuild func(version string) (model.Model, error), publish func(ModelIdentity, model.Model) error) (*LeaseObserver, error) {
	if lease == nil {
		return nil, ErrLeaseModelMissing
	}
	if lookup == nil {
		return nil, ErrLeaseObserverLookupMissing
	}
	if rebuild == nil {
		return nil, ErrLeaseRebuildMissing
	}
	if publish == nil {
		return nil, ErrLeasePublishMissing
	}
	return &LeaseObserver{agent: agent, lease: lease, lookup: lookup, rebuild: rebuild, publish: publish}, nil
}

// Name reports the stable name of this plugin instance.
func (o *LeaseObserver) Name() string { return "model-lease" }

// Material declares what this observer reads, when it reads it and what a failed
// reading leaves behind: one committed fact read after its commit, where a failed
// observation is a named gap and the fact keeps standing.
func (o *LeaseObserver) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortFactObservation,
		Timing:  plugin.TimingPostCommit,
		Failure: plugin.RecordGap,
	}
}

// ObserveCommit reads the fact one commit wrote and applies the model dimension
// of a configuration change owned by this observer's agent to the lease: the
// version move is carried under the model replacement metadata keys, and only a
// change stating the requested result asks the lease to install. A fact of
// another type, dimension, owner or result is passed over; a move whose start
// version is not the version in effect is refused by name; and the move itself
// is the lease's own rebuild, publication and installation, so a refused step
// installs no version.
func (o *LeaseObserver) ObserveCommit(ctx context.Context, id event.EventID) error {
	if o == nil || o.lease == nil {
		return nil
	}
	fact, err := o.lookup.CommittedFact(ctx, id)
	if err != nil {
		return err
	}
	if fact.Type != event.TypeConfigChange {
		return nil
	}
	if fact.Owner.AgentID != o.agent {
		return nil
	}
	if fact.Meta[event.MetaKeyConfigChangeDimension] != event.ConfigChangeDimensionModel {
		return nil
	}
	if fact.Meta[event.MetaKeyModelReplacementResult] != event.ModelReplacementResultRequested {
		return nil
	}
	to := fact.Meta[event.MetaKeyModelToVersion]
	if to == "" {
		return fmt.Errorf("%w: the model configuration change %s names no target version", ErrLeaseVersionMissing, id)
	}
	from := fact.Meta[event.MetaKeyModelFromVersion]
	held := o.lease.CurrentVersion()
	if from != "" && from != held {
		return fmt.Errorf("%w: the model configuration change %s starts at %q and the lease holds %q", ErrLeaseStaleReplacement, id, from, held)
	}
	_, err = o.lease.Replace(ctx, to, func() (model.Model, error) {
		return o.rebuild(to)
	}, o.publish)
	return err
}

type agentLeaseEntry struct {
	lease    *ModelLease
	rebuild  func(string) (model.Model, error)
	publish  func(ModelIdentity, model.Model) error
	observer *LeaseObserver
}

type leaseRuntime struct {
	mu           sync.RWMutex
	recorder     Recorder
	capture      Capture
	captureScope CaptureScope
	leases       map[event.AgentID]*agentLeaseEntry
	publications []ModelIdentity
	losses       []error
}

// NewLeaseRuntime returns the RL runtime state holder of one assembly for
// trajectory sampling, per-agent model leases, publications and commit losses.
func NewLeaseRuntime(recorder Recorder, capture Capture) *leaseRuntime {
	return &leaseRuntime{
		recorder: recorder,
		capture:  capture,
		leases:   map[event.AgentID]*agentLeaseEntry{},
	}
}

func (h *leaseRuntime) recorderWiredLocked() bool {
	return h != nil && h.recorder != nil
}

// CaptureScope reports the active request-view capture scope of this runtime.
func (h *leaseRuntime) CaptureScope() CaptureScope {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.captureScope
}

// BindLease registers or updates the model lease, callbacks and observer of one
// agent; when onlyIfAbsent is true an existing registration is left untouched.
func (h *leaseRuntime) BindLease(agentID event.AgentID, lease *ModelLease, rebuild func(string) (model.Model, error), publish func(ModelIdentity, model.Model) error, observer *LeaseObserver, onlyIfAbsent bool) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.leases == nil {
		h.leases = map[event.AgentID]*agentLeaseEntry{}
	}
	if entry, ok := h.leases[agentID]; ok && entry != nil {
		if onlyIfAbsent {
			return
		}
		entry.lease = lease
		entry.rebuild = rebuild
		entry.publish = publish
		if observer != nil {
			entry.observer = observer
		}
		return
	}
	h.leases[agentID] = &agentLeaseEntry{
		lease:    lease,
		rebuild:  rebuild,
		publish:  publish,
		observer: observer,
	}
}

// LeaseEntry reports the model lease and callbacks registered for one agent.
func (h *leaseRuntime) LeaseEntry(agentID event.AgentID) (*ModelLease, func(string) (model.Model, error), func(ModelIdentity, model.Model) error, bool) {
	if h == nil {
		return nil, nil, nil, false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	entry, ok := h.leases[agentID]
	if !ok || entry == nil {
		return nil, nil, nil, false
	}
	return entry.lease, entry.rebuild, entry.publish, true
}

// LeaseAgentIDs reports the agent identifiers carrying a registered model lease
// in sorted order.
func (h *leaseRuntime) LeaseAgentIDs() []event.AgentID {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	ids := make([]event.AgentID, 0, len(h.leases))
	for id := range h.leases {
		ids = append(ids, id)
	}
	h.mu.RUnlock()
	slices.Sort(ids)
	return ids
}

// SetObserver attaches the replacement observer of one agent's model lease.
func (h *leaseRuntime) SetObserver(agentID event.AgentID, observer *LeaseObserver) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.leases == nil {
		h.leases = map[event.AgentID]*agentLeaseEntry{}
	}
	if entry, ok := h.leases[agentID]; ok && entry != nil {
		entry.observer = observer
		return
	}
	h.leases[agentID] = &agentLeaseEntry{observer: observer}
}

// ObserverOf reports the replacement observer mounted for one agent, or nil.
func (h *leaseRuntime) ObserverOf(agentID event.AgentID) *LeaseObserver {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	entry, ok := h.leases[agentID]
	if !ok || entry == nil {
		return nil
	}
	return entry.observer
}

// RecordPublication appends one model version installed through the default
// publication entry.
func (h *leaseRuntime) RecordPublication(identity ModelIdentity) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.publications = append(h.publications, identity)
	h.mu.Unlock()
}

// RecordLoss appends one model configuration change commit failure.
func (h *leaseRuntime) RecordLoss(err error) {
	if h == nil || err == nil {
		return
	}
	h.mu.Lock()
	h.losses = append(h.losses, err)
	h.mu.Unlock()
}

// LeaseRecords reports owned copies of the installed model versions and model
// configuration change commit failures recorded on this runtime.
func (h *leaseRuntime) LeaseRecords() ([]ModelIdentity, []error) {
	if h == nil {
		return nil, nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return append([]ModelIdentity(nil), h.publications...), append([]error(nil), h.losses...)
}
