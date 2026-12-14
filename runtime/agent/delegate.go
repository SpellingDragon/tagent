package agent

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

// 契约: docs/wiki/agent/agent-architecture.md#subagent-loop
//
// Delegation is the record of one sub-agent call the agent admitted: the
// invocation and native call it is associated with, the address the delegated
// turn runs in, and the progress and terminal the admitted task reports under.
//
// The call is admitted as a task, so the caller is answered by a receipt and this
// record carries the later progress and terminal of that same task. The delegated
// admission keys its own suffix beside the call identity: the tool-call task the
// wrapper admits for the same native call is a distinct admission, and sharing
// the key would dedup the delegation into the wrapper's receipt. The delegated
// turn runs in the session the application selected explicitly, and a delegation
// never creates a private writable history of its own.
type Delegation struct {
	// InvocationID is the invocation that issued the delegation.
	InvocationID event.InvocationID
	// DecisionID is the decision that issued the delegation; it keeps the native
	// call identifier scoped to the call that produced it, because a native call
	// identifier is not globally unique.
	DecisionID event.DecisionID
	// CallID is the native provider call identifier of the delegated call, kept
	// byte-identical and never regenerated.
	CallID string
	// TaskID is the task the delegated call was admitted as, so its progress and
	// terminal associate with the call that issued it.
	TaskID event.TaskID
	// Sites names the execution site the delegated turn runs in and the
	// responsibility scope its notifications return to.
	Sites DelegationSites
	// TriggerSource is the trigger-source stamp the admission record carries.
	// The call_subagent tool stamps event.LineageDelegation, so a delegated call
	// is recorded as traffic the agent manages for itself; an empty stamp
	// records no source.
	TriggerSource string
	// Ref is the initiating binding reference the delegated request carries: the
	// delegated turn binds the target the application selected at the generation
	// its initiator took, and never the generation effective at its own start.
	Ref state.BindingRef
	// Status is the phase the admitted task reached; a terminal status is
	// reported only after the obligations of the delegated call are cleared.
	Status task.Status
	// Progress lists the notifications the admitted task produced, each with its
	// stable identity, so a repeated delivery of one notification records no
	// second fact.
	Progress []task.Notice
}

// DelegationSites is the two places one delegated call names: the execution site
// the delegated turn runs in and the responsibility scope its notifications
// return to. The two addresses are read together or not at all — a record that
// named one without the other could not tell a turn running where it was issued
// from a turn running in a site of its own — so they are one concept rather than
// two sibling fields.
//
// A record rebuilt from the task ledger after a restart carries the return site
// alone: its execution site is the continuation the declaration rebuilds, not a
// second address a task record could carry. The rebuilt entry is the settled
// round a reopen starts from; the site is re-derived when the round is served.
type DelegationSites struct {
	// Target is the execution site: the agent session address the delegated turn
	// runs in, minted for the delegated turn itself rather than borrowed from the
	// caller.
	Target event.Address
	// Issuer is the return site: the agent session address the delegated call was
	// issued from, the responsibility scope its notifications return to. An empty
	// issuer names the target itself, so a call running where it was issued
	// returns there.
	Issuer event.Address
}

// CloseRequest is one close of an agent: the address being closed and the
// timeout that bounds the quiesce it runs.
//
// A close stops injection first and quiesces to a fixed point, so it names the
// instant its explicit timeout fires: an unbounded close could wait forever
// beside work that never converges, and a close that returns while work is
// still flying reads an elapsed wait as a settled run. A request naming no
// timeout is refused by name rather than read as a wait without an end.
type CloseRequest struct {
	// Address is the address being closed; new input to it is refused first.
	Address event.Address
	// Timeout is the instant the explicit timeout of this close fires: the close
	// quiesces until that instant and reports what is still on the chain after
	// it.
	Timeout time.Time
	// Deadline is the spelling Timeout carried before it was renamed. A request
	// names the budget through either spelling and never through both at once.
	Deadline time.Time
}

// ErrCloseTimeoutMissing reports a close that names no timeout, and
// ErrCloseTimeoutConflict one that names two that disagree: an unbounded close
// is refused by name instead of waiting forever, and two instants are refused
// instead of one being preferred silently.
var (
	// ErrCloseTimeoutMissing reports a close request that names no timeout.
	ErrCloseTimeoutMissing = errors.New("agent: the close names no timeout")
	// ErrCloseTimeoutConflict reports a close request that names two timeouts
	// that disagree.
	ErrCloseTimeoutConflict = errors.New("agent: the close names two timeouts that disagree")
)

// Resolve reports the instant the timeout of this close fires: the one instant
// the request names, and a named refusal when it names none or two that
// disagree. Every face that runs a close reads its budget here, so the two
// spellings stay one budget.
func (req CloseRequest) Resolve() (time.Time, error) {
	switch {
	case !req.Timeout.IsZero() && !req.Deadline.IsZero() && !req.Timeout.Equal(req.Deadline):
		return time.Time{}, ErrCloseTimeoutConflict
	case !req.Timeout.IsZero():
		return req.Timeout, nil
	case !req.Deadline.IsZero():
		return req.Deadline, nil
	default:
		return time.Time{}, ErrCloseTimeoutMissing
	}
}

// CloseOutcome is the state one close ended in: at rest, out of budget with
// work still on the chain, or unjudged.
type CloseOutcome int

const (
	// CloseUnreached is the zero value: the close never reached its criterion.
	// A face that reports only whether an obligation settled leaves it unset.
	CloseUnreached CloseOutcome = iota
	// CloseQuiesced reports a run that reached rest: nothing it accepted is
	// unfinished and no notification of it stands unconsumed.
	CloseQuiesced
	// CloseCut reports a close that spent its budget with work still on the
	// chain. It is a normal return: the remaining work is on the chain and a
	// restart resumes it, so an offline run that cannot settle still closes.
	CloseCut
	// CloseBroken reports a close that could not judge the run, because an
	// account refused the read or its commit sequence never held.
	CloseBroken
)

// String renders the outcome as the word a report prints.
func (o CloseOutcome) String() string {
	switch o {
	case CloseQuiesced:
		return "quiesced"
	case CloseCut:
		return "cut"
	case CloseBroken:
		return "broken"
	default:
		return "unreached"
	}
}

// DrainReport is the outcome of one close: the state the close ended in,
// whether every accepted obligation reached real termination, and the work that
// was still open when the close reported.
type DrainReport struct {
	// Outcome is the state the close ended in.
	Outcome CloseOutcome
	// Drained reports whether every accepted obligation reached real termination.
	// It stays false while any producer has not confirmed its stop.
	Drained bool
	// Unsettled lists the work that was still open when the close reported, each
	// with the address it stands at and the reason it stayed open.
	Unsettled []UnsettledObligation
	// Failed names the answers a notification was settled on with a failed
	// terminal, each by the invocation whose turn ended failed, in the order the
	// chain committed them. An empty list is the close that settled its work on
	// completed answers alone; every entry names one failure whose cause a reader
	// finds on the same chain, so a close over failures is told from a clean one
	// instead of both reading as the same quiesce.
	Failed []event.InvocationID
}

// UnsettledObligation is one piece of work a close could not settle, paired with
// the address it stands at and the reason it stayed open.
type UnsettledObligation struct {
	// TaskID is the task the work belongs to, and empty for a notification no
	// task identity of this run names.
	TaskID event.TaskID
	// Address is the address the work stands at: the target a notification was
	// never accepted at, or the site that accepted one nobody consumed.
	Address event.Address
	// Source is the address the work came from, so a report names both ends of
	// the routing it could not settle.
	Source event.Address
	// FactKey is the stable identity of the fact one item stands on: the
	// notification a delivery waits on, or the driving fact of an input round no
	// answer closed, and empty for work that stands on no single fact.
	FactKey string
	// Reason is the readable reason the work could not be settled.
	Reason string
}

// DelegationTasks is the task face the ledger settles its delegations through:
// the admission of one delegated call, the transition that carries its
// notifications beside the settle, the obligations that still owe a settle or
// a delivery, and the flush that delivers one task's notifications.
//
// The redline list (4 rules):
// MUST report the obligation a fresh admission added, and keep it until real settlement.
// MUST commit a transition beside its pending notifications before the settle is reported.
// MUST NOT count a dedup or a refused admission as an obligation, nor withdraw one already booked.
// MUST NOT treat an offered notification as delivered before the target accepts it.
type DelegationTasks interface {
	// Admit admits one delegated call as a task. A repeated admission of the same
	// dedup key reports the task of the first admission as a dedup and adds no
	// obligation.
	Admit(ctx context.Context, spec task.Spec) (task.AdmissionReceipt, error)
	// Advance moves one task to the next status and submits the change beside its
	// pending notifications to the commit port first.
	Advance(ctx context.Context, taskID event.TaskID, to task.Status, mutation task.MutationID, outbox []task.Envelope) (task.CommitResult, error)
	// Obligations reports the obligations the task still owes, each classified
	// by the wait it is in.
	Obligations(ctx context.Context, taskID event.TaskID) (task.Obligations, error)
	// Flush delivers the notifications of one task whose obligations are still
	// open. Only an acceptance the target states explicitly clears one.
	Flush(ctx context.Context, taskID event.TaskID) error
}

// ErrDelegationIdentityMissing, ErrDelegationAddressIncomplete,
// ErrDelegationUnknown, ErrDelegationNotTerminal, ErrDelegationTerminal,
// ErrDelegationAdmissionRefused and ErrDelegationCommitRefused are the named
// refusals of the ledger: each one names the case it refuses instead of
// answering a silent default.
var (
	// ErrDelegationIdentityMissing reports a delegation that carries no complete
	// call identity, so no later progress or terminal could ever associate with
	// the call that issued it.
	ErrDelegationIdentityMissing = errors.New("agent: the delegation carries no call identity")
	// ErrDelegationAddressIncomplete reports a delegation whose target names no
	// complete agent session. The ledger never selects a session of its own.
	ErrDelegationAddressIncomplete = errors.New("agent: the delegation target names no complete agent session")
	// ErrDelegationIssuerIncomplete reports a delegation whose issuer names no
	// complete agent session, so no responsibility scope could receive its
	// notifications.
	ErrDelegationIssuerIncomplete = errors.New("agent: the delegation issuer names no complete agent session")
	// ErrDelegationUnknown reports a task this ledger holds no delegation for.
	ErrDelegationUnknown = errors.New("agent: the task is no delegation this ledger holds")
	// ErrDelegationNotTerminal reports a completion that carries no terminal
	// status.
	ErrDelegationNotTerminal = errors.New("agent: the completion carries no terminal status")
	// ErrDelegationTerminal reports a delegation that already reached a terminal.
	ErrDelegationTerminal = errors.New("agent: the delegation already reached a terminal")
	// ErrDelegationAdmissionRefused reports a delegated call the task face
	// refused to admit without naming a cause of its own.
	ErrDelegationAdmissionRefused = errors.New("agent: the delegated call was refused admission")
	// ErrDelegationCommitRefused reports a settle the commit port did not
	// store: the task moves nowhere and the ledger reports no terminal.
	ErrDelegationCommitRefused = errors.New("agent: the delegation settle was not committed")
	// ErrDelegationNotSettled reports a reopen of a delegation whose round has
	// not settled: only a settled round is followed by another one of the same
	// task, so a round still in flight is refused by name beside no second round.
	ErrDelegationNotSettled = errors.New("agent: the delegation has not settled, so no next round follows it")
	// ErrDelegationUnwired reports a delegated round asked for while this ledger
	// carries no resident loop, so nothing exists to run the execution site it
	// names.
	ErrDelegationUnwired = errors.New("agent: the delegation ledger carries no resident loop")
)

// noticeIdentity is the stable identity of one notification. A repeated
// delivery under the same identity records no second fact, and a retry keeps
// the identity it was created under.
type noticeIdentity struct {
	task  event.TaskID
	round int64
	kind  task.NoticeKind
	seq   int64
}

// identityOf reports the stable identity one notification carries.
func identityOf(notice task.Notice) noticeIdentity {
	return noticeIdentity{task: notice.TaskID, round: notice.Round, kind: notice.Kind, seq: notice.Seq}
}

// delegationEntry is the ledger entry of one admitted delegation: the record
// the caller reads, the pin that keeps the initiating generation held for the
// whole delegated turn, the notification identities already recorded, and the
// terminal waiting for the task's obligations to clear before it is reported.
type delegationEntry struct {
	record   Delegation
	pin      *state.BindingHandle
	round    int64
	seen     map[noticeIdentity]bool
	pending  task.Status
	booked   bool
	admitted time.Time
	// reopened is the terminal status the entry was moved out of by the last
	// ReopenRound, so a round nothing served is put back at the outcome it
	// reopened from instead of leaving the ledger reading a round in flight.
	reopened task.Status
}

// Delegator is one agent's sub-agent delegation ledger. It owns the call
// association, the progress and the terminal bookkeeping of every delegated
// call; the delegated turn itself runs on the borrowing face it hands out.
//
// The ledger never holds its own lock while it calls the task face or the
// state owner, and the Observe entry touches neither: a delivery runs while the
// manager holds its registry, so an observation may only record the fact.
//
// 契约: docs/wiki/agent/agent-architecture.md#subagent-loop
type Delegator struct {
	mu       sync.Mutex
	tasks    DelegationTasks
	holder   state.Borrow
	instance event.InstanceID
	entries  map[event.TaskID]*delegationEntry
	open     int
	// resident is the loop whose instances run the delegated turns this ledger
	// admits. A ledger beside no resident loop admits and settles calls exactly
	// as it does, and refuses a round it is asked to run by name.
	resident *Loop
}

// NewDelegator returns an empty delegation ledger over the task face and the
// state owner's borrowing face, scoped to one runtime instance.
func NewDelegator(tasks DelegationTasks, holder state.Borrow, instance event.InstanceID) *Delegator {
	return &Delegator{
		tasks:    tasks,
		holder:   holder,
		instance: instance,
		entries:  map[event.TaskID]*delegationEntry{},
	}
}

// RestoreEntry rebuilds the ledger entry of one delegation from the task it was
// admitted as, so a process restarted over the same durable account re-enters a
// delegated task through the round bookkeeping the process that served it held:
// the invocation and return site the entry reports to, the call it was admitted
// under and the terminal the task reached. The rebuilt entry books nothing and
// holds no pin — the generation the admitting process borrowed is gone and no
// round of this process is in flight — so the next ReopenRound moves it to the
// round a reactivation opens exactly as a live settled entry would.
//
// Only a task the delegation face admitted is rebuilt: a task of another family
// carries no delegation this ledger may reopen, and is refused by name. A task
// the ledger already holds is left exactly as it is, because the live entry is
// the one authority of its round. The rebuilt record carries the return site
// alone: the execution site is the address the continuation rebuilds from the
// declaration the delegated input travels with.
func (d *Delegator) RestoreEntry(taskID event.TaskID, spec task.Spec, status task.Status) error {
	if taskID == "" || spec.TriggerSource != event.LineageDelegation {
		return fmt.Errorf("%w: %s", ErrDelegationUnknown, taskID)
	}
	record := Delegation{
		InvocationID:  spec.InvocationID,
		CallID:        spec.CallID,
		TaskID:        taskID,
		Sites:         DelegationSites{Issuer: spec.Source},
		TriggerSource: spec.TriggerSource,
		Status:        status,
	}
	if decision, carried := decisionOfDedupKey(spec.DedupKey); carried {
		record.DecisionID = decision
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, held := d.entries[taskID]; held {
		return nil
	}
	d.entries[taskID] = &delegationEntry{
		record: record,
		seen:   map[noticeIdentity]bool{},
	}
	delegateDebug("tagent: delegation restored task=%s agent=%s status=%s", taskID, spec.Source.AgentID, delegationStatusName(status))
	return nil
}

// decisionOfDedupKey reports the decision a delegated call was admitted under,
// read from the admission identity the task carries: the identity is composed of
// the instance, the invocation, the decision and the native call, so a rebuilt
// entry recovers the decision the admission recorded instead of inventing one.
func decisionOfDedupKey(key task.DedupKey) (event.DecisionID, bool) {
	parts := strings.Split(string(key), "\x00")
	if len(parts) != 4 || parts[2] == "" {
		return "", false
	}
	return event.DecisionID(parts[2]), true
}

// Delegate admits one delegated call as a task and returns its admission
// receipt. The call identity and the application-selected target are required;
// the ledger neither invents a session nor accepts an incomplete target. The
// execution site the call runs in and the responsibility scope it reports back
// to are two places, so a call running in a site of its own still returns its
// notifications to the invocation that issued it.
//
// The delivery reconciliation barrier of the call is booked before the call is
// spawned, and the initiating generation is pinned beside it: a fresh admission
// keeps both until its terminal lands, while a dedup or a refused admission
// withdraws only this admission's booking and pin — the obligations that already
// exist are untouched.
// - The pin binds the application-selected target at the generation the initiating reference names, taken before the spawn: a publication landing mid-call never retargets the turn.
// - A dedup added no obligation: only this admission's pre-registration is withdrawn, and the obligations of the first admission stay untouched.
func (d *Delegator) Delegate(ctx context.Context, req Delegation) (task.AdmissionReceipt, error) {
	if req.InvocationID == "" || req.DecisionID == "" || req.CallID == "" {
		delegateDebug("tagent: delegation refused result=unnamed call=%q agent=%q", req.CallID, req.Sites.Target.AgentID)
		return task.AdmissionReceipt{}, ErrDelegationIdentityMissing
	}
	if !req.Sites.Target.IsComplete() {
		delegateDebug("tagent: delegation refused result=address call=%s agent=%s", req.CallID, req.Sites.Target.AgentID)
		return task.AdmissionReceipt{}, ErrDelegationAddressIncomplete
	}
	issuer := req.Sites.Issuer
	if issuer.IsZero() {
		issuer = req.Sites.Target
	}
	if !issuer.IsComplete() {
		delegateDebug("tagent: delegation refused result=issuer call=%s agent=%s", req.CallID, issuer.AgentID)
		return task.AdmissionReceipt{}, ErrDelegationIssuerIncomplete
	}
	pin, err := d.holder.BorrowDerived(ctx, state.BindingRef{
		AgentID:    issuer.AgentID,
		InstanceID: req.Ref.InstanceID,
		Generation: req.Ref.Generation,
	})
	if err != nil {
		delegateDebug("tagent: delegation refused result=pin call=%s agent=%s err=%v", req.CallID, issuer.AgentID, err)
		return task.AdmissionReceipt{}, err
	}
	d.mu.Lock()
	d.open++
	d.mu.Unlock()

	receipt, err := d.tasks.Admit(ctx, task.Spec{
		CallID: req.CallID,
		DedupKey: task.CallIdentity{
			InstanceID:   d.instance,
			InvocationID: req.InvocationID,
			DecisionID:   req.DecisionID,
			CallID:       req.CallID,
		}.DedupKey() + ":delegate",
		InvocationID:  req.InvocationID,
		InstanceID:    d.instance,
		Description:   fmt.Sprintf("delegate %s to %s", req.CallID, req.Sites.Target.AgentID),
		Source:        issuer,
		Target:        issuer,
		TriggerSource: req.TriggerSource,
		Execution:     executionSerialization,
	})
	if err != nil || !receipt.Accepted {
		d.withdrawBooking()
		_ = pin.Release(ctx)
		if err != nil {
			delegateDebug("tagent: delegation refused result=admission call=%s agent=%s err=%v", req.CallID, issuer.AgentID, err)
			return receipt, err
		}
		delegateDebug("tagent: delegation refused result=admission call=%s agent=%s", req.CallID, issuer.AgentID)
		return receipt, ErrDelegationAdmissionRefused
	}
	if receipt.Kind != task.AdmissionFresh {
		d.withdrawBooking()
		_ = pin.Release(ctx)
		delegateDebug("tagent: delegation admitted result=dedup task=%s agent=%s call=%s", receipt.TaskID, issuer.AgentID, req.CallID)
		return receipt, nil
	}
	record := req
	record.Sites.Issuer = issuer
	record.TaskID = receipt.TaskID
	record.Status = task.StatusAccepted
	record.Progress = nil
	d.mu.Lock()
	d.entries[receipt.TaskID] = &delegationEntry{
		record:   record,
		pin:      pin,
		round:    1,
		seen:     map[noticeIdentity]bool{},
		booked:   true,
		admitted: time.Now(),
	}
	d.mu.Unlock()
	delegateDebug("tagent: delegation admitted result=fresh task=%s agent=%s call=%s invocation=%s",
		receipt.TaskID, issuer.AgentID, req.CallID, req.InvocationID)
	return receipt, nil
}

// SetResident attaches the loop whose resident instances run the delegated turns this
// ledger admits. The setter is separate from the constructor so the declared
// construction shape of the ledger stays as it is.
func (d *Delegator) SetResident(loop *Loop) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.resident = loop
}

// Submit hands one delegated round to the resident instance of its execution site and
// answers the status it ended at beside the body it produced. The round runs beside the
// receipt the admission already returned, so the turn that issued the call never waits
// on it.
func (d *Delegator) Submit(ctx context.Context, in DelegatedInput) (DelegatedAnswer, error) {
	d.mu.Lock()
	resident := d.resident
	d.mu.Unlock()
	if resident == nil {
		return DelegatedAnswer{}, ErrDelegationUnwired
	}
	in = d.withBindingPlugins(ctx, in)
	return resident.SubmitDelegated(ctx, in)
}

// SubmitBeside hands one delegated round over exactly as Submit does, and reports the round's
// first commit to started: the caller that answers a delivery receipt hands the body over
// here, so the receipt it returns is the delivery rather than the acceptance of a round that
// may yet fail to land it.
func (d *Delegator) SubmitBeside(ctx context.Context, in DelegatedInput, started func(error)) (DelegatedAnswer, error) {
	d.mu.Lock()
	resident := d.resident
	d.mu.Unlock()
	if resident == nil {
		if started != nil {
			started(ErrDelegationUnwired)
		}
		return DelegatedAnswer{}, ErrDelegationUnwired
	}
	in = d.withBindingPlugins(ctx, in)
	return resident.SubmitDelegatedBeside(ctx, in, started)
}

// IssuerOf reports the issuing agent of an open delegation running at site, or
// false when no active delegation targets that site.
func (d *Delegator) IssuerOf(site event.Address) (event.AgentID, bool) {
	if d == nil || !site.IsComplete() {
		return "", false
	}
	_, issuer, ok := d.bindingLookup(site)
	return issuer, ok && issuer != ""
}

// withBindingPlugins fills empty binding plugins from the held generation of
// the delegated target agent, or of the issuing agent when the target is an
// ad-hoc assembly not published in the holder.
func (d *Delegator) withBindingPlugins(ctx context.Context, in DelegatedInput) DelegatedInput {
	if len(in.Binding.Plugins) > 0 || d.holder == nil || !in.Site.IsComplete() {
		return in
	}
	ref, issuer, _ := d.bindingLookup(in.Site)
	handle := d.borrowBindingForSite(ctx, in.Site.AgentID, issuer, ref)
	if handle == nil {
		return in
	}
	if len(handle.Binding.Plugins) > 0 {
		in.Binding.Plugins = append([]plugin.Instance(nil), handle.Binding.Plugins...)
	}
	_ = handle.Release(ctx)
	return in
}

// bindingLookup finds the open delegation matching site and returns its pinned
// generation reference and issuing agent.
func (d *Delegator) bindingLookup(site event.Address) (state.BindingRef, event.AgentID, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, entry := range d.entries {
		if isTerminalStatus(entry.record.Status) {
			continue
		}
		if entry.record.Sites.Target == site {
			return entry.record.Ref, entry.record.Sites.Issuer.AgentID, true
		}
		if entry.record.CallID != "" && entry.record.Sites.Issuer.SessionID != "" &&
			site.SessionID == event.SessionID(string(entry.record.Sites.Issuer.SessionID)+"#sub:"+entry.record.CallID) {
			return entry.record.Ref, entry.record.Sites.Issuer.AgentID, true
		}
	}
	return state.BindingRef{}, "", false
}

// borrowBindingForSite borrows the target agent binding at ref when pinned or
// from the current generation otherwise, falling back to issuer when target is
// not a published agent.
func (d *Delegator) borrowBindingForSite(ctx context.Context, target, issuer event.AgentID, ref state.BindingRef) *state.BindingHandle {
	borrowAgent := func(agentID event.AgentID) (*state.BindingHandle, error) {
		if agentID == "" {
			return nil, state.ErrAgentUnknown
		}
		if ref.Generation != 0 {
			return d.holder.BorrowDerived(ctx, state.BindingRef{
				AgentID:    agentID,
				InstanceID: ref.InstanceID,
				Generation: ref.Generation,
			})
		}
		return d.holder.Borrow(ctx, agentID)
	}
	handle, err := borrowAgent(target)
	if err == nil {
		return handle
	}
	if errors.Is(err, state.ErrAgentUnknown) && issuer != "" && issuer != target {
		handle, err = borrowAgent(issuer)
		if err == nil {
			return handle
		}
	}
	return nil
}

// Observe records one notification of an admitted delegation into the progress
// of the call it belongs to. A repeated delivery under the same stable identity
// records no second fact, and a terminal notification waits for the task's
// obligations to clear before it is reported.
//
// Observe touches no face but this ledger's own state: it may run while the
// manager holds its registry during a delivery.
func (d *Delegator) Observe(_ context.Context, notice task.Notice) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.entries[notice.TaskID]
	if !ok {
		return fmt.Errorf("%w: %s", ErrDelegationUnknown, notice.TaskID)
	}
	id := identityOf(notice)
	if entry.seen[id] {
		return nil
	}
	entry.seen[id] = true
	entry.record.Progress = append(entry.record.Progress, notice)
	switch notice.Kind {
	case task.NoticeSettled:
		d.pendLocked(entry, task.StatusSettled)
	case task.NoticeFailed:
		d.pendLocked(entry, task.StatusFailed)
	case task.NoticeCancelled:
		d.pendLocked(entry, task.StatusCancelled)
	case task.NoticeProgress:
		if entry.pending == task.StatusUnknown {
			entry.record.Status = task.StatusRunning
		}
	case task.NoticeAccepted:
		if entry.pending == task.StatusUnknown {
			entry.record.Status = task.StatusAccepted
		}
	}
	return nil
}

// Complete settles one admitted delegation with the terminal status and the
// fact identity the outcome points at, and returns the notification the settle
// carries. The settle is committed beside that notification first; the terminal
// is reported only once the task's obligations are cleared, so an obligation
// still open keeps the delegation where it is and a later Reconcile lands it.
func (d *Delegator) Complete(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID) (task.Notice, error) {
	return d.complete(ctx, taskID, status, fact, "")
}

// CompleteWithResult settles one admitted delegation exactly as Complete does,
// and carries the result body the settled call produced into the notification.
// The body is what a consumer of a task nobody drives reads: the turn that
// admitted the delegation has already ended, so the notification is the only
// material left. The body is bounded, and it stays out of the notification
// identity, so a retry of the same settle keeps its fact key.
func (d *Delegator) CompleteWithResult(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID, text string) (task.Notice, error) {
	return d.complete(ctx, taskID, status, fact, text)
}

// maxSettleNoticeText bounds the result body one settle notification carries,
// in bytes: a settled call may produce far more than a notification should
// carry, so the body is cut at the bound and marked as cut.
const maxSettleNoticeText = 8 << 10

// settleNoticeTextOf bounds the result body one settle notification carries and
// marks a body cut at the bound, so a reader tells a short result from a
// truncated one.
func settleNoticeTextOf(text string) string {
	if len(text) <= maxSettleNoticeText {
		return text
	}
	cut := maxSettleNoticeText
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "\n[truncated: the result body exceeds the notification bound]"
}

// complete is the shared body of Complete and CompleteWithResult: the terminal
// status decides the notification kind, and the text is carried under the
// notification identity exactly as the status and the fact reference are.
func (d *Delegator) complete(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID, text string) (task.Notice, error) {
	var kind task.NoticeKind
	switch status {
	case task.StatusSettled:
		kind = task.NoticeSettled
	case task.StatusFailed:
		kind = task.NoticeFailed
	case task.StatusCancelled:
		kind = task.NoticeCancelled
	default:
		delegateDebug("tagent: delegation refused result=status task=%s status=%s", taskID, delegationStatusName(status))
		return task.Notice{}, fmt.Errorf("%w: %v", ErrDelegationNotTerminal, status)
	}
	d.mu.Lock()
	entry, ok := d.entries[taskID]
	if !ok {
		d.mu.Unlock()
		delegateDebug("tagent: delegation refused result=unknown task=%s", taskID)
		return task.Notice{}, fmt.Errorf("%w: %s", ErrDelegationUnknown, taskID)
	}
	if entry.pending != task.StatusUnknown || isTerminalStatus(entry.record.Status) {
		standing := entry.record.Status
		d.mu.Unlock()
		delegateDebug("tagent: delegation refused result=terminal task=%s status=%s", taskID, delegationStatusName(standing))
		return task.Notice{}, fmt.Errorf("%w: %s", ErrDelegationTerminal, taskID)
	}
	notice := task.Notice{TaskID: taskID, Round: entry.round, Kind: kind, Seq: 0, Event: fact, Text: settleNoticeTextOf(text)}
	envelope := task.Envelope{
		Notice:         notice,
		Target:         entry.record.Sites.Issuer,
		Source:         entry.record.Sites.Issuer,
		TargetInstance: d.instance,
	}
	mutation := task.MutationID(fmt.Sprintf("settle:%s:%d", taskID, entry.round))
	d.mu.Unlock()

	result, err := d.tasks.Advance(ctx, taskID, status, mutation, []task.Envelope{envelope})
	if err != nil {
		delegateDebug("tagent: delegation refused result=advance task=%s err=%v", taskID, err)
		return task.Notice{}, err
	}
	if result != task.CommitCommitted {
		delegateDebug("tagent: delegation refused result=commit task=%s outcome=%v", taskID, result)
		return task.Notice{}, fmt.Errorf("%w: %v", ErrDelegationCommitRefused, result)
	}
	d.mu.Lock()
	if !entry.seen[identityOf(notice)] {
		entry.seen[identityOf(notice)] = true
		entry.record.Progress = append(entry.record.Progress, notice)
	}
	d.pendLocked(entry, status)
	d.mu.Unlock()

	if err := d.tasks.Flush(ctx, taskID); err != nil {
		delegateDebug("tagent: delegation settle withheld task=%s err=%v", taskID, err)
		return notice, err
	}
	if err := d.land(ctx, taskID); err != nil {
		return notice, err
	}
	if !d.terminalReported(taskID) {
		delegateDebug("tagent: delegation settle withheld task=%s status=%s", taskID, delegationStatusName(status))
	}
	return notice, nil
}

// terminalReported reports whether the record of one delegation already stands
// at a terminal status, so a settle that landed is told apart from one the open
// obligations still withhold.
func (d *Delegator) terminalReported(taskID event.TaskID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.entries[taskID]
	return ok && isTerminalStatus(entry.record.Status)
}

// Reconcile attempts the landing of one delegation again and reports the status
// the record stands at afterwards: the entry an earlier settle left pending
// lands here once every obligation has cleared.
func (d *Delegator) Reconcile(ctx context.Context, taskID event.TaskID) (task.Status, error) {
	if err := d.land(ctx, taskID); err != nil {
		return task.StatusUnknown, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.entries[taskID]
	if !ok {
		return task.StatusUnknown, fmt.Errorf("%w: %s", ErrDelegationUnknown, taskID)
	}
	return entry.record.Status, nil
}

// ReopenRound moves the ledger entry of one delegation to the round its task was
// reactivated into, so a task re-entered out of its settled outcome is served and
// settled as the next round of the same task instead of a second terminal of the
// round already landed.
//
// The round is the one the task state machine opened, taken from the reactivation
// that opened it: the ledger never counts rounds of its own, so the notification a
// re-entered round settles under keeps the identity the task carries. Only a
// settled entry reopens; a round still in flight is refused by name beside no
// second round, and the pre-registration the first round withdrew is booked again
// because a round of the task is once more in flight.
func (d *Delegator) ReopenRound(taskID event.TaskID, round int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.entries[taskID]
	if !ok {
		return fmt.Errorf("%w: %s", ErrDelegationUnknown, taskID)
	}
	if !isTerminalStatus(entry.record.Status) {
		return fmt.Errorf("%w: %s", ErrDelegationNotSettled, taskID)
	}
	entry.reopened = entry.record.Status
	entry.record.Status = task.StatusRunning
	entry.round = round
	entry.pending = task.StatusUnknown
	entry.admitted = time.Now()
	if !entry.booked {
		entry.booked = true
		d.open++
	}
	delegateDebug("tagent: delegation reopened task=%s round=%d", taskID, round)
	return nil
}

// CanReopenRound reports whether the ledger would reopen the entry of one
// delegation, without moving it: the entry the ledger holds and the terminal it
// stands at. A re-entry reads this before it opens the round of the task, so the
// only mutation left to put back when the reopen itself is refused is the round
// the task machine already opened.
func (d *Delegator) CanReopenRound(taskID event.TaskID) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.entries[taskID]
	if !ok {
		return fmt.Errorf("%w: %s", ErrDelegationUnknown, taskID)
	}
	if !isTerminalStatus(entry.record.Status) {
		return fmt.Errorf("%w: %s", ErrDelegationNotSettled, taskID)
	}
	return nil
}

// AbandonRound withdraws the reopening of one round, because nothing served it:
// the entry goes back to the terminal it reopened from, the terminal waiting to
// land is forgotten and the pre-registration the reopen booked is withdrawn. A
// ledger that is not holding that round is left as it is, so a rollback of a
// round already settled moves nothing.
func (d *Delegator) AbandonRound(taskID event.TaskID, round int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.entries[taskID]
	if !ok || entry.round != round || isTerminalStatus(entry.record.Status) {
		return
	}
	if entry.reopened != task.StatusUnknown {
		entry.record.Status = entry.reopened
	}
	entry.pending = task.StatusUnknown
	if entry.booked {
		entry.booked = false
		d.withdrawBookingLocked()
	}
	delegateDebug("tagent: delegation abandoned task=%s round=%d status=%s", taskID, round, delegationStatusName(entry.record.Status))
}

// land reports the pending terminal of one delegation once its obligations are
// cleared. While any obligation is still open the terminal stays withheld and
// the record stands where it was; when none is left, the terminal is recorded,
// the delivery reconciliation barrier is closed and the initiating generation
// is released. The terminal that lands here is the one line the delegation face
// writes at INFO, from the settle of the caller and from a later reconcile
// alike: it carries the task, the agent that issued the call and the elapsed
// life of the call.
func (d *Delegator) land(ctx context.Context, taskID event.TaskID) error {
	d.mu.Lock()
	entry, ok := d.entries[taskID]
	if !ok {
		d.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrDelegationUnknown, taskID)
	}
	pending := entry.pending
	d.mu.Unlock()
	if pending == task.StatusUnknown {
		return nil
	}
	open, err := d.tasks.Obligations(ctx, taskID)
	if err != nil {
		return err
	}
	if open.Count > 0 {
		return nil
	}
	d.mu.Lock()
	var pin *state.BindingHandle
	landed := task.StatusUnknown
	if entry.pending != task.StatusUnknown {
		entry.record.Status = entry.pending
		landed = entry.pending
		entry.pending = task.StatusUnknown
		if entry.booked {
			entry.booked = false
			d.withdrawBookingLocked()
		}
		pin = entry.pin
		entry.pin = nil
	}
	agentID := entry.record.Sites.Issuer.AgentID
	elapsed := time.Since(entry.admitted)
	d.mu.Unlock()
	if landed != task.StatusUnknown {
		delegateInfo("tagent: delegation settled task=%s agent=%s status=%s elapsed=%s",
			taskID, agentID, delegationStatusName(landed), elapsed.Round(time.Microsecond))
	}
	if pin != nil {
		return pin.Release(ctx)
	}
	return nil
}

// View reports the delegations one invocation issued, in the order their tasks
// were admitted, each as a copy the caller may read freely: the call
// association, the progress and the status the record stands at.
func (d *Delegator) View(owner event.InvocationID) []Delegation {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]Delegation, 0, len(d.entries))
	for _, entry := range d.entries {
		if entry.record.InvocationID != owner {
			continue
		}
		record := entry.record
		record.Progress = append([]task.Notice(nil), entry.record.Progress...)
		out = append(out, record)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TaskID < out[j].TaskID })
	return out
}

// OwnerOf reports the invocation that issued the delegation a task was admitted
// as, so a notification of a multi-level task always finds the owner that
// issued its call and never a neighbour.
func (d *Delegator) OwnerOf(taskID event.TaskID) (event.InvocationID, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.entries[taskID]
	if !ok {
		return "", false
	}
	return entry.record.InvocationID, true
}

// Pending reports how many admitted delegations this ledger still books: each
// fresh admission books one before the spawn and keeps it until its terminal
// lands, while a dedup or a refused admission books none.
func (d *Delegator) Pending() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.open
}

// TurnBorrow returns the borrowing face the delegated turn of one admitted
// delegation runs under. Every borrow it opens resolves on the generation the
// initiating reference names — the application-selected target at that
// generation — and a derived borrow of a nested delegation is forced onto the
// same generation, so a chain of delegations never drifts onto the latest one.
func (d *Delegator) TurnBorrow(taskID event.TaskID) (state.Borrow, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.entries[taskID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrDelegationUnknown, taskID)
	}
	return turnBorrow{
		holder: d.holder,
		ref: state.BindingRef{
			InstanceID: entry.record.Ref.InstanceID,
			Generation: entry.record.Ref.Generation,
		},
	}, nil
}

// pendLocked marks the terminal one notification carries as waiting for the
// task's obligations to clear; the record never moves to a terminal before that.
func (d *Delegator) pendLocked(entry *delegationEntry, status task.Status) {
	if entry.pending == task.StatusUnknown && !isTerminalStatus(entry.record.Status) {
		entry.pending = status
	}
}

// withdrawBooking withdraws one admission's pre-registration from the delivery
// reconciliation barrier count.
func (d *Delegator) withdrawBooking() {
	d.mu.Lock()
	d.withdrawBookingLocked()
	d.mu.Unlock()
}

// withdrawBookingLocked withdraws one admission's pre-registration while the
// ledger lock is already held.
func (d *Delegator) withdrawBookingLocked() {
	if d.open > 0 {
		d.open--
	}
}

// isTerminalStatus reports whether one status is a terminal outcome.
func isTerminalStatus(status task.Status) bool {
	return status == task.StatusSettled || status == task.StatusFailed || status == task.StatusCancelled
}

// delegationStatusName renders one task status as the name an observation line
// carries, so a line names the phase it reports instead of an ordinal.
func delegationStatusName(status task.Status) string {
	switch status {
	case task.StatusAccepted:
		return "accepted"
	case task.StatusRunning:
		return "running"
	case task.StatusSettled:
		return "settled"
	case task.StatusFailed:
		return "failed"
	case task.StatusCancelled:
		return "cancelled"
	case task.StatusAwaitingApproval:
		return "awaiting_approval"
	default:
		return "unknown"
	}
}

// delegateDebug renders one line of the delegation face at DEBUG: the admission
// the ledger admitted, deduplicated or refused, and the settle it withheld
// while an obligation is still open. A line carries the task, the agent, the
// native call identity and the outcome word — labels and identities only.
//
// The redline list (3 rules):
// MUST stay a bypass: a failing logger is a missing line, never a failed delegation.
// MUST keep one line per admission, per refusal and per withheld settle.
// MUST NOT render the delegated prompt, the target input or the model output.
func delegateDebug(format string, args ...any) {
	logger := frameworkLogger()
	if logger == nil {
		return
	}
	defer func() { _ = recover() }()
	logger.Debugf(format, args...)
}

// delegateInfo renders the one line a delegation writes at INFO when its
// terminal really lands: the task, the agent whose turn ran, the terminal
// status and the elapsed life of the call from admission to the report. A
// delegation is a turn of another agent, so its completion belongs beside the
// turn boundaries rather than in the per-fact detail.
//
// The redline list (3 rules):
// MUST be written once per landed terminal, whatever entry landed it.
// MUST stay a bypass: a failing logger is a missing line, never a withheld terminal.
// MUST NOT render the delegated prompt, the target input or the model output.
func delegateInfo(format string, args ...any) {
	logger := frameworkLogger()
	if logger == nil {
		return
	}
	defer func() { _ = recover() }()
	logger.Infof(format, args...)
}

// turnBorrow is the borrowing face of one delegated turn: every borrow names
// the agent the turn asks for on the instance and generation the initiating
// reference carried, so the turn never reads the global latest table and a
// nested delegation inherits the very same generation.
type turnBorrow struct {
	holder state.Borrow
	ref    state.BindingRef
}

// Borrow returns a handle to the binding of the initiating generation for one
// agent, held for the whole life of the borrow.
func (t turnBorrow) Borrow(ctx context.Context, agentID event.AgentID) (*state.BindingHandle, error) {
	return t.holder.BorrowDerived(ctx, state.BindingRef{
		AgentID:    agentID,
		InstanceID: t.ref.InstanceID,
		Generation: t.ref.Generation,
	})
}

// BorrowDerived returns a handle on the initiating generation for the agent the
// reference names; the generation of the passed reference is never taken, so a
// delegated borrow cannot drift onto another generation.
func (t turnBorrow) BorrowDerived(ctx context.Context, ref state.BindingRef) (*state.BindingHandle, error) {
	return t.holder.BorrowDerived(ctx, state.BindingRef{
		AgentID:    ref.AgentID,
		InstanceID: t.ref.InstanceID,
		Generation: t.ref.Generation,
	})
}
