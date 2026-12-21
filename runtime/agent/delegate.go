package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
)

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

// DelegationTasks admits, settles, consumes, and queries delegated tasks on the
// originating session's single fact ledger.
//
//   - A fresh admission persists TaskAdmitted on Session(spec.Source); duplicate dedup keys return the original receipt without writing another fact.
//   - Settlement persists TaskSettled with a terminal status on Session(source) before in-memory state advances.
//   - PendingReflow returns settled unconsumed tasks owned by source, including crash-recovery StatusInterrupted entries, until Consume persists TaskConsumed.
type DelegationTasks interface {
	// Admit admits one delegated call under its Spec on Session(spec.Source).
	Admit(ctx context.Context, spec task.Spec) (task.AdmissionReceipt, error)
	// Settle records a terminal status for taskID on Session(source).
	Settle(ctx context.Context, source event.Address, taskID event.TaskID, status task.Status, resultText string, resultEvent event.EventID) error
	// PendingReflow returns terminal tasks owned by source not yet consumed.
	PendingReflow(source event.Address) []task.TaskEntry
	// Consume marks a settled task as consumed on Session(source).
	Consume(ctx context.Context, source event.Address, taskID event.TaskID, consumedEvent event.EventID) error
	// UnsettledTasks returns admitted tasks not yet in a terminal status.
	UnsettledTasks(source ...event.Address) []task.TaskEntry
}

// TaskFactCommitter appends one encoded task lifecycle fact to the originating
// session's single fact ledger and returns the committed fact metadata.
type TaskFactCommitter func(ctx context.Context, scope event.Address, id event.EventID, factType string, body []byte) (plugin.CommittedFact, error)

// LedgerTasks implements DelegationTasks over a single-ledger MemoryRegistry,
// an in-memory dedup table, and the originating session's fact committer.
type LedgerTasks struct {
	mu        sync.Mutex
	seq       uint64
	registry  *task.MemoryRegistry
	admission *task.MemoryAdmission
	commit    TaskFactCommitter
}

var _ DelegationTasks = (*LedgerTasks)(nil)

// NewLedgerTasks constructs a single-ledger DelegationTasks adapter.
func NewLedgerTasks(registry *task.MemoryRegistry, admission *task.MemoryAdmission, commit TaskFactCommitter) *LedgerTasks {
	if admission == nil {
		admission = task.NewMemoryAdmission()
	}
	return &LedgerTasks{
		registry:  registry,
		admission: admission,
		commit:    commit,
	}
}

// commitTaskFact appends one encoded task lifecycle fact and folds it into the
// originating session's single-ledger registry.
func (l *LedgerTasks) commitTaskFact(ctx context.Context, source event.Address, factID event.EventID, body []byte) error {
	committed, err := l.commit(ctx, source, factID, task.TaskRecordFactType, body)
	if err != nil {
		return err
	}
	if committed.ID == "" {
		committed.ID = factID
	}
	if committed.Type == "" {
		committed.Type = task.TaskRecordFactType
	}
	if len(committed.Body) == 0 {
		committed.Body = body
	}
	return l.registry.Apply(ctx, source, committed)
}

// Admit checks deduplication and concurrency limits, commits TaskAdmitted on
// Session(spec.Source), and folds the committed record into the registry.
func (l *LedgerTasks) Admit(ctx context.Context, spec task.Spec) (task.AdmissionReceipt, error) {
	if l == nil || l.commit == nil || l.registry == nil {
		return task.AdmissionReceipt{}, ErrDelegationCommitRefused
	}
	if !spec.Source.IsComplete() {
		return task.AdmissionReceipt{}, task.ErrSpecMissing
	}
	if spec.DedupKey != "" {
		if existing, ok := l.admission.Lookup(spec.DedupKey); ok {
			return task.AdmissionReceipt{
				CallID:   spec.CallID,
				TaskID:   existing,
				Accepted: true,
				Kind:     task.AdmissionDedup,
			}, nil
		}
	}
	if err := l.registry.CheckConcurrencyLimit(spec.Source); err != nil {
		return task.AdmissionReceipt{}, err
	}
	taskID := spec.TaskID
	if taskID == "" {
		l.mu.Lock()
		l.seq++
		seq := l.seq
		l.mu.Unlock()
		taskID = event.TaskID(fmt.Sprintf("task-%s-%s-%d", spec.Source.SessionID, spec.CallID, seq))
	}
	receipt := l.admission.AdmitKey(spec.DedupKey, spec.CallID, taskID)
	if receipt.Kind != task.AdmissionFresh {
		return receipt, nil
	}
	spec.TaskID = taskID
	body, err := task.EncodeAdmittedFact(taskID, spec)
	if err != nil {
		l.admission.Forget(taskID)
		return task.AdmissionReceipt{}, err
	}
	if err := l.commitTaskFact(ctx, spec.Source, event.EventID("task-admitted-"+string(taskID)), body); err != nil {
		l.admission.Forget(taskID)
		return task.AdmissionReceipt{}, err
	}
	return receipt, nil
}

// Settle commits TaskSettled with a terminal status on Session(source) and folds
// it into the registry.
func (l *LedgerTasks) Settle(ctx context.Context, source event.Address, taskID event.TaskID, status task.Status, resultText string, resultEvent event.EventID) error {
	if l == nil || l.commit == nil || l.registry == nil {
		return ErrDelegationCommitRefused
	}
	if !status.IsTerminal() {
		return fmt.Errorf("%w: %v", ErrDelegationNotTerminal, status)
	}
	if entry, ok := l.registry.Get(taskID); ok {
		if !source.IsComplete() {
			source = entry.Spec.Source
		}
		if entry.Status.IsTerminal() {
			return nil
		}
	}
	if !source.IsComplete() {
		return task.ErrTaskNotFound
	}
	body, err := task.EncodeSettledFact(taskID, status, resultText, resultEvent)
	if err != nil {
		return err
	}
	return l.commitTaskFact(ctx, source, event.EventID("task-settled-"+string(taskID)), body)
}

// PendingReflow returns terminal tasks owned by source that have not yet been consumed.
func (l *LedgerTasks) PendingReflow(source event.Address) []task.TaskEntry {
	if l == nil || l.registry == nil {
		return nil
	}
	return l.registry.PendingReflow(source)
}

// Consume commits TaskConsumed on Session(source) and folds it into the registry.
func (l *LedgerTasks) Consume(ctx context.Context, source event.Address, taskID event.TaskID, consumedEvent event.EventID) error {
	if l == nil || l.commit == nil || l.registry == nil {
		return ErrDelegationCommitRefused
	}
	if entry, ok := l.registry.Get(taskID); ok {
		if !source.IsComplete() {
			source = entry.Spec.Source
		}
		if entry.Consumed {
			return nil
		}
	}
	if !source.IsComplete() {
		return task.ErrTaskNotFound
	}
	body, err := task.EncodeConsumedFact(taskID, consumedEvent)
	if err != nil {
		return err
	}
	return l.commitTaskFact(ctx, source, event.EventID("task-consumed-"+string(taskID)), body)
}

// UnsettledTasks returns admitted tasks whose status is not terminal.
func (l *LedgerTasks) UnsettledTasks(source ...event.Address) []task.TaskEntry {
	if l == nil || l.registry == nil {
		return nil
	}
	return l.registry.UnsettledTasks(source...)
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

// delegationEntry holds the call association and local notification log of one
// admitted delegation while the single task ledger owns its lifecycle state.
type delegationEntry struct {
	record   Delegation
	round    int64
	seen     map[noticeIdentity]bool
	admitted time.Time
}

// Delegator is one agent's sub-agent delegation ledger. It binds call
// associations to the single-ledger DelegationTasks port and forwards delegated
// turns to its resident Loop.
type Delegator struct {
	mu       sync.Mutex
	tasks    DelegationTasks
	bindings *state.Bindings
	instance event.InstanceID
	entries  map[event.TaskID]*delegationEntry
	resident *Loop
}

// NewDelegator returns an empty delegation ledger over the single-ledger task
// face and the state owner's borrowing face, scoped to one runtime instance.
func NewDelegator(tasks DelegationTasks, bindings *state.Bindings, instance event.InstanceID) *Delegator {
	return &Delegator{
		tasks:    tasks,
		bindings: bindings,
		instance: instance,
		entries:  map[event.TaskID]*delegationEntry{},
	}
}

// PendingReflow returns settled unconsumed tasks owned by source.
func (d *Delegator) PendingReflow(source event.Address) []task.TaskEntry {
	if d == nil || d.tasks == nil {
		return nil
	}
	return d.tasks.PendingReflow(source)
}

// Delegate admits one delegated call as a task on Session(issuer) and returns
// its admission receipt.
//
//   - A repeated admission of the same dedup key returns the original receipt without recording a duplicate task.
//   - A refused or failed admission leaves no local entry behind.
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
		if err != nil {
			delegateDebug("tagent: delegation refused result=admission call=%s agent=%s err=%v", req.CallID, issuer.AgentID, err)
			return receipt, err
		}
		delegateDebug("tagent: delegation refused result=admission call=%s agent=%s", req.CallID, issuer.AgentID)
		return receipt, ErrDelegationAdmissionRefused
	}
	if receipt.Kind != task.AdmissionFresh {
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
		round:    1,
		seen:     map[noticeIdentity]bool{},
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
	in = d.withBindingFlow(ctx, in)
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
	in = d.withBindingFlow(ctx, in)
	return resident.SubmitDelegatedBeside(ctx, in, started)
}

// withBindingFlow fills a delegated binding from the static binding table: a
// declared target receives every field its binding left empty, while an ad-hoc
// target inherits only the faces its issuer lends.
func (d *Delegator) withBindingFlow(_ context.Context, in DelegatedInput) DelegatedInput {
	if d == nil || d.bindings == nil || !in.Site.IsComplete() {
		return in
	}
	if declared, err := d.bindings.Get(in.Site.AgentID); err == nil {
		in.Binding = inheritDeclaredBinding(in.Binding, declared)
		return in
	}
	if _, issuer, ok := d.bindingLookup(in.Site); ok && issuer != "" && issuer != in.Site.AgentID {
		if declared, err := d.bindings.Get(issuer); err == nil {
			in.Binding = inheritIssuerBinding(in.Binding, declared)
		}
	}
	return in
}

// bindingLookup finds the open delegation matching site and reports its issuing
// agent.
func (d *Delegator) bindingLookup(site event.Address) (state.AgentBinding, event.AgentID, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, entry := range d.entries {
		if isTerminalStatus(entry.record.Status) {
			continue
		}
		if entry.record.Sites.Target == site {
			return state.AgentBinding{}, entry.record.Sites.Issuer.AgentID, true
		}
		if entry.record.CallID != "" && entry.record.Sites.Issuer.SessionID != "" &&
			site.SessionID == event.SessionID(string(entry.record.Sites.Issuer.SessionID)+"#sub:"+entry.record.CallID) {
			return state.AgentBinding{}, entry.record.Sites.Issuer.AgentID, true
		}
	}
	return state.AgentBinding{}, "", false
}

// Observe records one notification of an admitted delegation into the local
// progress log. A repeated delivery under the same identity records no second entry.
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
		entry.record.Status = task.StatusSettled
	case task.NoticeFailed:
		entry.record.Status = task.StatusFailed
	case task.NoticeCancelled:
		entry.record.Status = task.StatusCancelled
	case task.NoticeInterrupted:
		entry.record.Status = task.StatusInterrupted
	case task.NoticeProgress:
		if !entry.record.Status.IsTerminal() {
			entry.record.Status = task.StatusRunning
		}
	case task.NoticeAccepted:
		if !entry.record.Status.IsTerminal() {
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

// complete commits the terminal TaskSettled fact on Session(issuer) before
// updating local bookkeeping and emitting the settled INFO line.
func (d *Delegator) complete(ctx context.Context, taskID event.TaskID, status task.Status, fact event.EventID, text string) (task.Notice, error) {
	var kind task.NoticeKind
	switch status {
	case task.StatusSettled:
		kind = task.NoticeSettled
	case task.StatusFailed:
		kind = task.NoticeFailed
	case task.StatusCancelled:
		kind = task.NoticeCancelled
	case task.StatusInterrupted:
		kind = task.NoticeInterrupted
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
	if isTerminalStatus(entry.record.Status) {
		standing := entry.record.Status
		d.mu.Unlock()
		delegateDebug("tagent: delegation refused result=terminal task=%s status=%s", taskID, delegationStatusName(standing))
		return task.Notice{}, fmt.Errorf("%w: %s", ErrDelegationTerminal, taskID)
	}
	issuer := entry.record.Sites.Issuer
	bounded := settleNoticeTextOf(text)
	notice := task.Notice{TaskID: taskID, Round: entry.round, Kind: kind, Seq: 0, Event: fact, Text: bounded}
	d.mu.Unlock()

	if err := d.tasks.Settle(ctx, issuer, taskID, status, bounded, fact); err != nil {
		delegateDebug("tagent: delegation refused result=settle task=%s err=%v", taskID, err)
		return task.Notice{}, err
	}
	d.mu.Lock()
	if !entry.seen[identityOf(notice)] {
		entry.seen[identityOf(notice)] = true
		entry.record.Progress = append(entry.record.Progress, notice)
	}
	entry.record.Status = status
	agentID := entry.record.Sites.Issuer.AgentID
	elapsed := time.Since(entry.admitted)
	d.mu.Unlock()

	delegateInfo("tagent: delegation settled task=%s agent=%s status=%s elapsed=%s",
		taskID, agentID, delegationStatusName(status), elapsed.Round(time.Microsecond))
	return notice, nil
}

// Reconcile synchronizes one delegation entry from the single task ledger and
// returns its current status.
func (d *Delegator) Reconcile(ctx context.Context, taskID event.TaskID) (task.Status, error) {
	if err := ctx.Err(); err != nil {
		return task.StatusUnknown, err
	}
	d.mu.Lock()
	entry, ok := d.entries[taskID]
	if !ok {
		d.mu.Unlock()
		return task.StatusUnknown, fmt.Errorf("%w: %s", ErrDelegationUnknown, taskID)
	}
	issuer := entry.record.Sites.Issuer
	status := entry.record.Status
	d.mu.Unlock()
	if !status.IsTerminal() && d.tasks != nil {
		for _, pending := range d.tasks.PendingReflow(issuer) {
			if pending.TaskID == taskID {
				d.mu.Lock()
				entry.record.Status = pending.Status
				status = pending.Status
				d.mu.Unlock()
				break
			}
		}
	}
	return status, nil
}

// Pending reports the number of unsettled admitted tasks on the single task ledger.
func (d *Delegator) Pending() int {
	if d == nil || d.tasks == nil {
		return 0
	}
	return len(d.tasks.UnsettledTasks())
}

// isTerminalStatus reports whether one status is a terminal outcome.
func isTerminalStatus(status task.Status) bool {
	return status.IsTerminal()
}

// delegationStatusName renders one task status as its canonical lowercase name.
func delegationStatusName(status task.Status) string {
	return status.String()
}

// delegateDebug renders one line of the delegation face at DEBUG.
func delegateDebug(format string, args ...any) {
	logger := frameworkLogger()
	if logger == nil {
		return
	}
	defer func() { _ = recover() }()
	logger.Debugf(format, args...)
}

// delegateInfo renders the one line a delegation writes at INFO when its
// terminal really lands.
func delegateInfo(format string, args ...any) {
	logger := frameworkLogger()
	if logger == nil {
		return
	}
	defer func() { _ = recover() }()
	logger.Infof(format, args...)
}
