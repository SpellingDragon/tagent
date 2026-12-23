package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/api/view"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/runtime/task/approval"

	trpclog "trpc.group/trpc-go/trpc-agent-go/log"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// executionSerialization names the serialized execution a dispatched tool call
// is admitted under: at most one effective model decision per session at a
// time, the rest queued.
const executionSerialization task.Serialization = "session-serialized"

const (
	// observedWindow bounds how many committed fact identities one loop
	// remembers for its single-observation guard.
	observedWindow = 4096
	// instanceBindingWindow bounds how many mounted address bindings remain
	// readable after the consumer that mounted them ended.
	instanceBindingWindow = 4096
	// maxRecordingLosses bounds how many observation or training recording losses
	// one loop retains in FIFO arrival order.
	maxRecordingLosses = 512
	// eventBodyFormat names the committed event body schema the observation
	// payload encodes under.
	eventBodyFormat = "tagent.event.v1"
)

// FactResolver reports the native tool message one recorded result fact
// carries. The fact identity comes from the settled notification of a call, so
// the loop pairs the tool message with the call it answers.
type FactResolver func(id event.EventID) (model.Message, bool)

// FactCommit is the one commit face of the facts the loop produces: it stores
// the whole event as the ledger of the run keeps it and reports the identity
// that fact committed under, minting one for an event that arrives without an
// identity. The identity it answers is the one the After pass reads back, so an
// observation never reconstructs the fact it observes. A commit that did not
// land reports no identity beside the named failure, so no caller ever answers
// a commitment over a fact the ledger refused.
//
// The redline list (3 rules):
// store the whole event as it stands, minting an identity only for an event that carries none.
// report the identity that fact committed under, so the observation reads that very fact back.
// report a refused commit beside no identity, so the caller decides what a fact that never landed means.
type FactCommit func(evt event.Event) (event.EventID, error)

// FactCommitScoped is the commit face of the facts a producer outside a dispatch
// files for an agent they speak about rather than inside: the range such a fact
// belongs to is not the chain of the agent it names, so the producer states it
// and this face carries it to the ledger unchanged. A fact that belongs to no
// session chain — a configuration change of the model, the binding or another
// dimension is folded by the global consumers of the run — states the framework
// range here.
//
// The redline list (2 rules):
// land the fact under the range the caller states, deriving none from the address it carries.
// report a refused commit beside no identity, so the caller decides what a fact that never landed means.
type FactCommitScoped func(evt event.Event, scope durable.Scope) (event.EventID, error)

// FactCommitter commits one event in the stated scope and returns its assigned header and freshness.
type FactCommitter func(ctx context.Context, evt event.Event, scope durable.Scope) (durable.CommittedFact, error)

// FactPipelines assembles the ordered plugin pipeline of one agent, so the
// After pass of a fact the loop commits outside a dispatch — the ready input of
// a range, the output of a drive, the settled delivery of a call — runs through
// the very faces the published generation of that agent carries. A refused
// assembly stays a named gap beside the committed fact: observation is a
// bypass, never part of the commit.
//
// The redline list (2 rules):
// assemble the faces of the published generation of the named agent, in its declared order.
// Does not run a second observation beside the pipeline it answers.
type FactPipelines func(agentID event.AgentID) (*plugin.Flow, error)

// factPipelineName is the stable name a refused fact pipeline assembly is
// reported under, so a fact that committed without its observation is readable
// as a gap by the face that failed to assemble.
const factPipelineName = "fact-pipeline"

// ErrFactPipelineUnwired reports a committed fact the loop could not observe
// because no pipeline face was attached: a gap by name, never a silently
// dropped observation.
var ErrFactPipelineUnwired = errors.New("agent: no fact pipeline is attached to observe through")

// Turn is the outcome one invocation's drive reports: the number of decisions
// it ran and the terminal its latest decision reduced to.
type Turn struct {
	// InvocationID is the range the turn belongs to.
	InvocationID event.InvocationID
	// DecisionCount is the number of model decisions the turn ran.
	DecisionCount int
	// Terminal is the terminal the latest decision reduced to, or KindUnknown
	// while no decision reached one.
	Terminal model.Kind
	// Failure is the raw cause the latest decision's reduction recorded when its
	// terminal is KindFailed, and it stands empty otherwise. It is the text a
	// host delivers when a failed turn produced no deliverable body; a reduction
	// that observed no cause leaves it empty rather than inventing one.
	Failure string
	// FinalRound names why the closing round of this drive ran: the round budget
	// or the time budget was spent, so the latest decision delivers instead of
	// continuing. It stands empty for a drive that ended on its own terminal.
	FinalRound FinalRoundReason
}

// Loop drives the persistent event loop of one invocation: borrow the binding
// generation effective at execution start, aggregate the range's own input,
// assemble one native model request, reduce that request through the single
// terminal entry point, admit every tool call through the task wrapper, and
// let the settled notification backflow drive the next decision of the same
// invocation. One invocation runs its own decisions over its own transcript,
// so two invocations of one session are never batched together: each
// aggregates only its own ready input and each keeps its own decisions
// independent of the other's terminal.
// - This loop is the runtime's only tool-call loop: no framework Runner or LLMAgent drives a second loop beside it. The terminal of a decision is read from the reduction outcome and never re-derived here: this file does not classify the six states and does not judge the terminal on stream mechanics.
// - A decision borrows the binding generation effective when it starts executing and keeps that handle until the work it set in motion has ended, while a publication during the decision never changes the generation it runs with.
// - A settled task notification backflows to the invocation that issued the call and drives that invocation's next decision, which borrows the generation effective at its own start — never one chosen in advance.
// - The watchdog budget of a drive is read at the boundary between its rounds: the round that boundary finds the budget spent is the closing round, and the drive ends when that round returns. The budget is the one the drive's own agent declares, and the loop's default while that agent declares none.
type Loop struct {
	bindings *state.Bindings
	slots    *state.Occupancy
	instance event.InstanceID
	facts    FactResolver

	mu      sync.Mutex
	seq     uint64
	intakes map[event.InvocationID]*intake
	// ended names the ranges whose intake this loop may recycle, oldest first: a
	// range mints its intake once and a resident run mints one range per segment, so
	// the bookkeeping of the least recently ended range leaves the map once
	// intakeWindow ended ranges stand in it.
	ended      []event.InvocationID
	history    HistoryFace
	commit     FactCommit
	scoped     FactCommitScoped
	committer  FactCommitter
	pipelines  FactPipelines
	taskLedger DelegationTasks
	present    PresentationSink
	boundary   RequestFace
	// *writers is the ledger the close of this agent reads the real stop of every
	// production of this loop through: the loop builds it for itself, so the
	// registration stays private to the productions it names while a close reads
	// it through the loop's own Begin and Stopped.
	*writers
	final  FinalRoundPolicy
	finals map[event.AgentID]FinalRoundPolicy
	losses []RecordingLoss
	// externalFactObserver reports whether committed-fact observation is owned
	// by an external single-channel observer rather than the loop's inline pass.
	externalFactObserver bool
	// consumers is the loop's only Consumer set. Once assigned it is never replaced;
	// its own stopped bit is the permanent terminal marker.
	consumers *Consumers
	// instances names the one consumption instance of each address this loop drives,
	// whoever mounted it.
	instances map[event.Address]*Consumer
	flight    map[event.Address]modelFlight
	observed  map[event.EventID]struct{}
	// observedOrder and observedNext form the bounded ring the single-observation
	// guard evicts from: a key past the window leaves the set so a long-lived
	// loop keeps a fixed memory ceiling.
	observedOrder []event.EventID
	observedNext  int
	// instanceBindings keeps the bounded per-address binding summary the
	// observation pass reads for an address whose consumer already left the
	// live registry.
	instanceBindings     map[event.Address]instanceBinding
	instanceBindingOrder []event.Address
	instanceBindingNext  int
	// fuses holds the execution-side storm fuse this loop admits under: the
	// per-response call cap, which a drive that declares one for itself
	// replaces. A cap at zero is the fuse off, so a loop beside no declaration
	// admits exactly what it admitted before the fuse existed.
	fuses      FuseLimits
	agentFuses map[event.AgentID]FuseLimits
	// book is the approval face a fuse parks a batch through. A loop beside no
	// book refuses a parked batch whole instead of truncating it, so a storm is
	// never cut down to a limit nobody approved.
	book ApprovalBook
	// deliveryPending reports an address whose delivery account still owes a
	// target; the idle reaper of the attached consumer set reads it before it
	// reclaims an address. Nil names no unsettled delivery anywhere.
	deliveryPending func(event.Address) bool
}

// NewLoop returns the event loop over the state owner's borrowing face, the
// session decision-slot ledger and the fact resolver that turns a recorded
// result fact into the native tool message it carries.
func NewLoop(bindings *state.Bindings, slots *state.Occupancy, instance event.InstanceID, facts FactResolver) *Loop {
	return &Loop{
		bindings:         bindings,
		slots:            slots,
		instance:         instance,
		facts:            facts,
		intakes:          map[event.InvocationID]*intake{},
		instances:        map[event.Address]*Consumer{},
		flight:           map[event.Address]modelFlight{},
		observed:         map[event.EventID]struct{}{},
		instanceBindings: map[event.Address]instanceBinding{},
		fuses:            FuseLimits{},
		book:             nil,
		writers:          newWriters(),
	}
}

// consumerDebug renders one line of the consumer face at DEBUG: the drive's start
// and end beside each decision the drive consumed. The consumer is the turn driver
// of one invocation, and a line carries identities, counts and the terminal, never
// transcript content.
//
// The redline list (3 rules):
// stay a bypass: a failing logger is a missing line, never a failed drive.
// keep the INFO stream bounded by leaving every consumer line at DEBUG.
// Does not render transcript, message or tool-output content.
func consumerDebug(format string, args ...any) {
	logger := frameworkLogger()
	if logger == nil {
		return
	}
	defer func() { _ = recover() }()
	logger.Debugf(format, args...)
}

// logSwapLock guards every access to the framework logger beside a running
// consumer: the observation tests swap the default while consumer goroutines
// read it, and an unsynchronized pair is a data race the detector names.
var logSwapLock sync.RWMutex

// frameworkLogger reports the framework logger under the swap lock.
func frameworkLogger() trpclog.Logger {
	logSwapLock.RLock()
	defer logSwapLock.RUnlock()
	return trpclog.Default
}

// SwapFrameworkLogger points the framework logger at the observer and answers
// the restore that puts the default back, both under the swap lock.
//
// The redline list (3 rules):
// swap under the same lock every framework reader takes, so an observation never races a running consumer.
// answer a restore that holds the logger the swap found, never a value read beside the lock.
// Does not read or write the framework logger outside that lock.
func SwapFrameworkLogger(observer trpclog.Logger) func() {
	logSwapLock.Lock()
	defer logSwapLock.Unlock()
	original := trpclog.Default
	trpclog.Default = observer
	return func() {
		logSwapLock.Lock()
		defer logSwapLock.Unlock()
		trpclog.Default = original
	}
}

// consumerWarn renders one line of the consumer face at WARN beside a fact the
// commit face refused: a notice fact and a delivery fact answer no caller, so
// the refused commit is reported here rather than swallowed, and the bypass
// discipline of the consumer face applies to this line too.
//
// The redline list (3 rules):
// stay a bypass: a failing logger is a missing line, never a failed drive.
// carry the named cause beside the identity of the fact family it belongs to.
// Does not render transcript, message or tool-output content.
func consumerWarn(format string, args ...any) {
	logger := frameworkLogger()
	if logger == nil {
		return
	}
	defer func() { _ = recover() }()
	logger.Warnf(format, args...)
}

// consumerError renders one line of the consumer face at ERROR beside a fact the
// commit face refused where the absence of that fact changes what the run does
// rather than only what it can be audited for: the delivery fact of a call is
// the record three read faces answer from, so a run that carries on without it
// drives a result the chain never names. The bypass discipline of the consumer
// face applies to this line too.
//
// The redline list (3 rules):
// stay a bypass: a failing logger is a missing line, never a failed drive.
// carry the named cause beside the identity of the fact family it belongs to.
// Does not render transcript, message or tool-output content.
func consumerError(format string, args ...any) {
	logger := frameworkLogger()
	if logger == nil {
		return
	}
	defer func() { _ = recover() }()
	logger.Errorf(format, args...)
}

// Backflow admits one notification of a call into the range of the invocation
// that issued that call, so it drives that range's next decision and no other. A
// progress notification commits as a notice fact of that range and nothing
// more: the chain is the truth of the report, and a report of the pipeline's
// own rounds is never material a decision reads. A non-terminal notification
// that is not progress carries no result to pair and is ignored here. The
// settled delivery commits as the delivery fact of the range before it is handed
// on, so the delivery boundary of a call is observed as the fact it is; the
// After pass of that fact runs beside the notification rather than under the
// cancellation of the caller that delivered it, because observation is a bypass.
//
// The committed delivery fact is named to the consumer of the range beside the
// wake: a result whose segment already closed stands behind the answer that
// segment landed, so no position of the chain opens a segment on it by itself,
// and the wake that names it is the account that says this fact still drives. The
// message the tool result carries reaches the intake of the range beside that
// fact, so the in-process drive reads the very result the notification delivered;
// a reader of the chain reads it from the result fact the notification names.
//
// - The wake names the fact only while the task is not awaited by a flying segment and not already consumed: an awaited result is paired by that segment's harvest, and a consumed one drives nothing, so neither is read twice.
// - A loop that drives no set keeps its backflow parked in the intake; a set that carries no instance for the address wakes nothing and starts none.
// - A delivery fact the commit face refuses is reported to the caller beside the handover that stands anyway: the result reaches the intake of the range in this process, and the record of that handover is the one thing the chain is missing, so the caller holding the notification keeps it owed rather than recording a consumption for a hand-over no fact names.
// - The refusal is reported at ERROR, because a run that drives the result beside no delivery fact answers three read faces — the replay fold, the call identity, the host delivery record — with material the chain does not carry.
// - A refused progress fact answers no caller and is reported here alone: no notification is owed for a report of the pipeline's own rounds, so a progress report never reaches the return below.
func (l *Loop) Backflow(invocationID event.InvocationID, notice task.Notice) error {
	switch notice.Kind {
	case task.NoticeProgress:
		return l.commitProgressFact(invocationID, notice)
	case task.NoticeSettled, task.NoticeFailed, task.NoticeCancelled, task.NoticeInterrupted:
	default:
		return nil
	}
	in := l.intakeFor(invocationID)
	addr := in.rangeAddress()
	key, commitErr := l.commitSettled(context.Background(), invocationID, addr, notice)
	if commitErr != nil {
		consumerError("tagent: the delivery fact of task %s did not commit: %v", notice.TaskID, commitErr)
		return commitErr
	}
	msg := model.Message{Role: model.RoleTool}
	if l.facts != nil {
		if got, ok := l.facts(notice.Event); ok {
			msg = got
		}
	}
	in.deliver(notice.TaskID, delivered{msg: msg, fact: notice.Event})
	if key != "" {
		if consumers := l.drivingSet(); consumers != nil {
			consumers.wakeFact(addr, key)
		}
	}
	return nil
}

// WakeAddress ensures the resident Consumer of one address and signals that facts
// arrived. A committed body never needs a separate drive, whether its target was busy,
// idle, or already bound without a mounted Consumer.
func (l *Loop) WakeAddress(addr event.Address) *Consumer {
	if l == nil {
		return nil
	}
	consumer := l.residentOf().Ensure(addr)
	if consumer == nil {
		return nil
	}
	consumer.Wake()
	return consumer
}

// commitProgressFact commits one progress notification as a notice fact of the
// range that issued the call, and parks nothing beside it: the fact is the audit
// and projection record of the report, and a progress report is never input
// material of a decision — the model is told what the user asked, never what the
// task pipeline is doing in its rounds.
func (l *Loop) commitProgressFact(invocationID event.InvocationID, notice task.Notice) error {
	in := l.intakeFor(invocationID)
	addr := in.rangeAddress()
	if !addr.IsComplete() {
		return nil
	}
	if _, err := l.commitNotice(invocationID, addr, notice); err != nil {
		consumerWarn("tagent: the notice fact of task %s did not commit: %v", notice.TaskID, err)
		return err
	}
	return nil
}

// commitNotice commits one progress notification as the notice fact of its
// range: the stable identity of the notification beside the material it
// records, owned by the range address and scoped to the invocation that issued
// the call. The fact enters the mapped sequence of the session chain like every
// other committed fact of the range, and it answers no call: the report of
// in-flight work is audit and projection material, never an answer to the call
// and never input a decision speaks from. The notification's own four-tuple
// stays its identity: the fact reference it carries names the work it reports
// and never replaces that identity.
func (l *Loop) commitNotice(invocationID event.InvocationID, addr event.Address, notice task.Notice) (event.EventID, error) {
	return l.commitFactKey(context.Background(), addr.AgentID, event.Event{
		Key:       NoticeFactKey(invocationID, notice),
		Type:      event.TypeFeedback,
		Timestamp: time.Now(),
		Meta: map[string]string{
			event.MetaKeyEventSummary: string(notice.Kind),
			event.MetaKeyNoticeKind:   string(notice.Kind),
			event.MetaKeyTaskID:       string(notice.TaskID),
		},
		Message:      progressNoteOf(notice),
		Owner:        addr,
		Source:       addr,
		Target:       addr,
		InvocationID: invocationID,
		TaskID:       notice.TaskID,
		InstanceID:   l.instance,
	})
}

// NoticeFactPrefix reports the identity prefix every notice fact of one range
// carries: the range marker of the fact family, spelled as hex so the identity
// stays a canonical event key. A read face selects the notifications of that
// range alone through it.
func NoticeFactPrefix(invocationID event.InvocationID) event.EventID {
	return event.EventID(hex.EncodeToString([]byte(noticeKeyPrefix(string(invocationID)))))
}

// NoticeFactKey reports the canonical identity one notification commits under:
// the identity prefix of its range beside the notification's own stable
// four-tuple. A retried delivery of one notification keeps that identity, so the
// chain appends the notice once.
func NoticeFactKey(invocationID event.InvocationID, notice task.Notice) event.EventID {
	return event.EventID(string(NoticeFactPrefix(invocationID)) + hex.EncodeToString([]byte(notice.FactKey())))
}

// noticeKeyPrefix composes the range marker of the notice fact family: the
// length of the invocation identity beside the identity itself, so two ranges
// whose identities nest never share a prefix.
func noticeKeyPrefix(invocationID string) string {
	return "notice\x00" + strconv.Itoa(len(invocationID)) + "\x00" + invocationID + "\x00"
}

// SetExternalFactObserver selects whether committed-fact observation runs
// through an external single-channel observer instead of the loop's inline pass.
func (l *Loop) SetExternalFactObserver(enabled bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.externalFactObserver = enabled
	l.mu.Unlock()
}

// observeFact runs the After pass of one fact of one range, once: the identity
// the fact committed under is remembered by the range, so the fact a boundary
// meets again — the head input of the drive, or the input that landed in flight
// and is read at every boundary from then on — is observed exactly once.
//
// - The trigger of a range is the first source stamp observed before it takes a decision; a fact that lands in flight never rewrites it.
func (l *Loop) observeFact(ctx context.Context, inv Invocation, evt event.Event) {
	if evt.Key == "" {
		return
	}
	in := l.intakeFor(inv.InvocationID)
	in.mu.Lock()
	if in.decisions == 0 && in.trigger == "" {
		in.trigger = evt.Meta[event.MetaKeyTriggerSource]
	}
	observed := in.observed[evt.Key]
	in.observed[evt.Key] = true
	in.mu.Unlock()
	if observed {
		return
	}
	l.mu.Lock()
	external, history := l.externalFactObserver, l.history
	l.mu.Unlock()
	if external {
		return
	}
	if reader, ok := history.(interface {
		SessionFactHeader(event.Address, event.EventID) (durable.FactHeader, bool)
	}); ok {
		if hdr, found := reader.SessionFactHeader(inv.Address, evt.Key); found && (hdr.Seq != 0 || hdr.PayloadSHA256 != "") {
			l.observeOnceWithHeader(ctx, inv.Address.AgentID, evt, hdr.Seq, hdr.PayloadSHA256)
			return
		}
	}
	l.observeOnce(ctx, inv.Address.AgentID, evt)
}

// startsRange reports whether one committed fact starts the range it belongs to:
// the input an invocation aggregates, and the notification an unattended
// follow-up turn commits as the material its drive reads at the head. Every
// other fact — the reasoning, the calls and the output of a round, and the
// notice a running call admits — belongs to the range already in flight and
// never opens one. It is the criterion the session chain moves its
// ended-material boundary by (assembly admitsRange), so a fact of the range in
// flight never moves that boundary either; the loop keeps its own copy because
// the boundary read crosses the transcript face alone, and both copies name the
// same judgement.
//
// - The instruction and material facts of a delegated batch start no range; only the task that closes the batch does, so a batch whose task never landed drives nothing.
func startsRange(evt event.Event) bool {
	if evt.Type == event.TypeExternalInput {
		switch evt.Meta[delegatedPartMeta] {
		case delegatedPartInstruction, delegatedPartMaterial:
			return false
		}
		return true
	}
	return evt.Type == event.TypeFeedback && evt.Meta[event.MetaKeyTriggerSource] == "task"
}

// delegatedPartMeta, delegatedPartInstruction, delegatedPartMaterial,
// delegatedPartTask and delegatedSourceMeta stamp the parts of one delegated
// input batch: the instruction the round runs under, one projection per material
// the call handed over, and the task that closes the batch. The instruction and
// the material projections are the material of the range the task opens, and
// only the task starts it. The source key of one material rides its fact's meta
// as lineage — the material is the projection of that committed source event,
// never the source's identity reused as a key of the site's chain.
const (
	delegatedPartMeta        = "delegated_part"
	delegatedPartInstruction = "instruction"
	delegatedPartMaterial    = "material"
	delegatedPartTask        = "task"
	delegatedSourceMeta      = "delegated_source"
	delegatedAncestorsMeta   = "delegation_ancestors"
)

// delegatedSiteStamp renders the stable identity of one execution site inside
// the keys its instruction and material projections commit under: the complete
// address, never a stamp of the round itself, so two sites that share a caller
// session never share a projection key while a retried round of one site lands
// no second fact under the key its instruction already names.
func delegatedSiteStamp(site event.Address) string {
	return string(site.AgentID) + "@" + string(site.SessionID)
}

// outputMetaTerminal, outputMetaFailure, outputMetaFinalRound, outputMetaTrigger
// and outputMetaDecisionCount name the entries one agent_output records its closed
// turn under: the terminal the latest decision reduced to, the raw cause of a
// failed turn, the reason the closing round ran, the trigger lineage the range
// opened on, and the number of decisions the turn ran. They stand beside the input
// relation and never replace it, so a reader rebuilds the whole closed turn from
// the chain.
const (
	outputMetaTerminal      = "terminal"
	outputMetaFailure       = "failure"
	outputMetaFinalRound    = "final_round"
	outputMetaTrigger       = "trigger"
	outputMetaDecisionCount = "decision_count"
)

// outputMetaDeliveryOwed, outputMetaDeliveryTargetAgent,
// outputMetaDeliveryTargetSession and outputMetaDeliveryLineage name the
// delivery obligation one turn-end output declares (W1 01, ADR 0002). The
// declaration rides on the agent_output fact itself, in the same commit as the
// body, so "an answer landed and its obligation did not" is not a shape the
// chain can take: the atomicity is the commit's, not a second write's. The
// identity of the obligation is derived from the fact key by the delivery layer
// (assembly/host_delivery.go) — never stamped here — so this package carries no
// delivery identity of its own. The keys are pass-through business metadata
// (event.MetaPrefix) and must stay byte-identical to the assembly-side spellings
// that read them back (deliveryOwedMeta and its siblings).
const (
	outputMetaDeliveryOwed          = event.MetaPrefix + "delivery_owed"
	outputMetaDeliveryTargetAgent   = event.MetaPrefix + "delivery_target_agent"
	outputMetaDeliveryTargetSession = event.MetaPrefix + "delivery_target_session"
	outputMetaDeliveryLineage       = event.MetaPrefix + "delivery_lineage"
)

// outputMetaDeliveryUserLineage is the lineage a turn that names no trigger
// source declares: the user stamp the delivery layer reads back for the same
// turn (assembly's deliveryLineageOf). The two spellings name one semantic, so
// an obligation declared by a plain user turn carries the lineage the live
// delivery would have given it instead of an empty entry.
const outputMetaDeliveryUserLineage = "user"

// commitOutput commits the assistant output one ended drive answers with as the
// turn-end fact of the range and runs its After pass: the message the drive
// commits to the transcript of its session beside the decision, invocation and
// address it belongs to, so the turn end is one committed fact of the run and
// not a line derived from the outcome afterwards. The fact records the stable
// fields of the closed turn beside the input relation it consumed — the
// terminal, the failure cause, the closing-round reason, the trigger lineage and
// the decision count — so a reader of the chain rebuilds the turn itself. A
// commit the ledger refuses is reported to the caller of the drive beside a
// failed terminal, so a turn never answers completed over a fact that never
// landed.
// - The owed declaration is one more entry of the same fact: a turn that answers with a body owes that body to its own address, and a turn with no deliverable body declares no obligation, so no obligation can outlive it.
func (l *Loop) commitOutput(ctx context.Context, inv Invocation, decision Decision, outcome model.Outcome, inputs []event.EventID) error {
	encoded, err := json.Marshal(inputs)
	if err != nil {
		return fmt.Errorf("tagent: encode the output's input relations: %w", err)
	}
	failure := ""
	if outcome.Kind == model.KindFailed {
		if cause := outcome.Cause(); cause != nil {
			failure = strings.TrimSpace(cause.Error())
		}
	}
	decisionCount, finalRound, trigger := l.closingTurnOf(inv.InvocationID)
	meta := map[string]string{
		event.MetaKeyInputEvents: string(encoded),
		outputMetaTerminal:       outcome.Kind.String(),
		outputMetaFailure:        failure,
		outputMetaFinalRound:     string(finalRound),
		outputMetaTrigger:        trigger,
		outputMetaDecisionCount:  strconv.Itoa(decisionCount),
	}
	passCausalMeta := func(evt event.Event) {
		for k, v := range evt.Meta {
			if v == "" || meta[k] != "" {
				continue
			}
			if strings.HasSuffix(k, ".watermark") || strings.HasSuffix(k, ".rule") {
				meta[k] = v
			}
		}
	}
	for _, evt := range inv.Ready {
		passCausalMeta(evt)
	}
	if len(inputs) > 0 {
		if facts := l.sessionFacts(inv.Address); len(facts) > 0 {
			consumed := make(map[event.EventID]bool, len(inputs))
			for _, key := range inputs {
				if key != "" {
					consumed[key] = true
				}
			}
			for _, evt := range facts {
				if consumed[evt.Key] {
					passCausalMeta(evt)
				}
			}
		}
	}
	if carriesDeliverableBody(assistantOf(outcome)) && !isSilentInvocation(inv) {
		meta[outputMetaDeliveryOwed] = "1"
		meta[outputMetaDeliveryTargetAgent] = string(inv.Address.AgentID)
		meta[outputMetaDeliveryTargetSession] = string(inv.Address.SessionID)
		lineage := strings.TrimSpace(trigger)
		if lineage == "" {
			lineage = outputMetaDeliveryUserLineage
		}
		meta[outputMetaDeliveryLineage] = lineage
	}
	return l.commitFact(ctx, inv.Address.AgentID, event.Event{
		Type:         event.TypeAgentOutput,
		Timestamp:    time.Now(),
		Message:      assistantOf(outcome),
		Owner:        inv.Address,
		Source:       inv.Address,
		Target:       inv.Address,
		InvocationID: inv.InvocationID,
		InstanceID:   inv.Instance,
		DecisionID:   decision.DecisionID,
		EpisodeID:    episodeOfReady(inv.Ready),
		Meta:         meta,
	})
}

// carriesDeliverableBody reports whether one turn-end message is a body a
// delivery could carry: a plain assistant answer with text and no tool call.
// The test is the producer-side half of the owed declaration and the same shape
// the delivery layer reads back off the chain (assembly's assistantBodyOf), so a
// declared obligation always names a body the layer can send.
func carriesDeliverableBody(msg model.Message) bool {
	if msg.Role != model.RoleAssistant || len(msg.ToolCalls) > 0 {
		return false
	}
	return strings.TrimSpace(msg.Content) != ""
}

// isSilentInvocation reports whether any ready input event suppresses outbound delivery obligations.
func isSilentInvocation(inv Invocation) bool {
	for _, evt := range inv.Ready {
		if event.IsSilentDelivery(evt) {
			return true
		}
	}
	return false
}

// closingTurnOf reports the stable closing fields of one range's turn: the
// number of decisions it ran, the reason its closing round ran, and the trigger
// lineage its opening material carried.
func (l *Loop) closingTurnOf(invocationID event.InvocationID) (decisions int, finalRound FinalRoundReason, trigger string) {
	in := l.intakeFor(invocationID)
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.decisions, in.finalRound, in.trigger
}

// commitCalls commits the assistant message one decision issued its tool calls
// as the call fact of the range, before the calls it names are admitted: the
// message the model produced beside every call identity, function name and the
// arguments as the model issued them, landed as its own fact of the run. The
// call fact is what the projection restores the pairing a later request replays
// from — beside the result facts the calls settle into, the chain keeps both
// sides of every call-result pair and a restart recovers the pairing from the
// facts alone. A commit the ledger refuses ends the decision beside the named
// error before any call it names is admitted, so a call never executes over a
// fact that never landed.
func (l *Loop) commitCalls(ctx context.Context, inv Invocation, decision Decision, outcome model.Outcome) error {
	return l.commitFact(ctx, inv.Address.AgentID, event.Event{
		Type:         event.TypeThinkingPlan,
		Timestamp:    time.Now(),
		Message:      assistantOf(outcome),
		Owner:        inv.Address,
		Source:       inv.Address,
		Target:       inv.Address,
		InvocationID: inv.InvocationID,
		InstanceID:   inv.Instance,
		DecisionID:   decision.DecisionID,
		EpisodeID:    episodeOfReady(inv.Ready),
	})
}

// commitSettled commits one settled notification as the delivery fact of the
// range it settles into, beside the task it belongs to and the address the
// notification was accepted at, and answers the identity it landed under. The
// fact is the one the delivery family renders from the notification, so the
// delivery face that commits the same notification later meets this fact and its
// commit is the repeat rather than a second record. A notification that arrived
// before the range recorded its own address commits no fact: the fact of a
// delivery names the range it lands in. A refused commit answers no identity
// beside the named cause.
//
// - The result the notification carries is not copied onto the fact: the result fact the notice names is its own record on the chain, and the in-process hand-over carries the message to the intake that drives on it.
func (l *Loop) commitSettled(ctx context.Context, invocationID event.InvocationID, addr event.Address, notice task.Notice) (event.EventID, error) {
	if addr.AgentID == "" || addr.SessionID == "" {
		return "", nil
	}
	evt := task.DeliveryFactOf(notice, addr, l.instance, invocationID)
	return l.commitFactKey(ctx, addr.AgentID, evt)
}

// commitFact commits one fact of the run through the attached commit face and
// runs the After pass of that fact through the pipeline of the named agent. A
// loop beside no commit face commits nothing and observes nothing; a commit
// face beside no pipeline face still commits the fact but leaves its
// observation unnetted, so the missing face is a named gap beside a fact that
// stays committed as it stands. A refused commit is reported to the caller, so
// the loop never carries on as if a fact that never landed had landed.
func (l *Loop) commitFact(ctx context.Context, agentID event.AgentID, evt event.Event) error {
	_, err := l.commitFactKey(ctx, agentID, evt)
	return err
}

// commitFactKey commits one fact of the run through the attached commit face and
// runs the After pass of that fact, and reports the identity the fact committed
// under. An empty identity beside no error reports a loop that committed
// nothing: a loop beside no commit face commits nothing and observes nothing,
// while a commit face beside no pipeline face still commits the fact but leaves
// its observation unnetted, so the missing face is a named gap beside a fact
// that stays committed as it stands. A refused commit reports no identity
// beside the named failure and runs no After pass, because no committed fact
// stands there to observe.
func (l *Loop) commitFactKey(ctx context.Context, agentID event.AgentID, evt event.Event) (event.EventID, error) {
	return l.commitFactInRange(ctx, agentID, evt, durable.Scope{})
}

// commitFactInRange commits one fact of the run through the face its range belongs
// to and runs the After pass of that fact, and reports the identity the fact
// committed under. A zero scope leaves the range to the fact's own owner, which is
// the face the loop's own productions commit through; a stated scope names the
// range of a fact a producer outside a dispatch files. An empty identity beside no
// error reports a loop that committed nothing: a loop beside no face for that range
// commits nothing and observes nothing, while a commit face beside no pipeline face
// still commits the fact but leaves its observation unnetted, so the missing face
// is a named gap beside a fact that stays committed as it stands. A refused commit
// reports no identity beside the named failure and runs no After pass, because no
// committed fact stands there to observe.
func (l *Loop) commitFactInRange(ctx context.Context, agentID event.AgentID, evt event.Event, scope durable.Scope) (event.EventID, error) {
	l.mu.Lock()
	commit, scoped, committer, external := l.commit, l.scoped, l.committer, l.externalFactObserver
	l.mu.Unlock()
	if committer != nil {
		committed, err := committer(ctx, evt, scope)
		if err != nil {
			return "", err
		}
		if committed.Header.ID == "" {
			return "", nil
		}
		if !committed.Fresh || external {
			return committed.Header.ID, nil
		}
		evt.Key = committed.Header.ID
		if !committed.Header.Timestamp.IsZero() {
			evt.Timestamp = committed.Header.Timestamp
		}
		l.observeOnceWithHeader(ctx, agentID, evt, committed.Header.Seq, committed.Header.PayloadSHA256)
		return committed.Header.ID, nil
	}
	var key event.EventID
	var err error
	if scope.IsZero() {
		if commit == nil {
			return "", nil
		}
		key, err = commit(evt)
	} else {
		if scoped == nil {
			return "", nil
		}
		key, err = scoped(evt, scope)
	}
	if err != nil {
		return "", err
	}
	if key == "" {
		return "", nil
	}
	evt.Key = key
	if !external {
		l.observeOnceWithHeader(ctx, agentID, evt, 0, "")
	}
	return key, nil
}

// observeOnce runs the committed-fact PostHook pass of one fact exactly once
// per loop: the fact identity is recorded before the observers run, so a fact
// observed by the commit path is never observed again by the pull path. A
// PostHook failure is recorded as a RecordingLoss beside a visible gap and
// never rolls the committed fact back.
//
// - The instance binding mounted for the event owner answers first, so a
// declared or ad-hoc sub-agent observes through the flow its resident
// consumer carries even when its agent identity is absent from the static table.
func (l *Loop) observeOnce(ctx context.Context, agentID event.AgentID, evt event.Event) {
	l.observeOnceWithHeader(ctx, agentID, evt, 0, "")
}

func (l *Loop) observeOnceWithHeader(ctx context.Context, agentID event.AgentID, evt event.Event, seq int64, payloadSHA256 string) {
	if evt.Key == "" {
		return
	}
	l.mu.Lock()
	if l.observed == nil {
		l.observed = map[event.EventID]struct{}{}
	}
	if _, seen := l.observed[evt.Key]; seen {
		l.mu.Unlock()
		return
	}
	l.rememberObservedLocked(evt.Key)
	pipelines := l.pipelines
	bindings := l.bindings
	var instance *Consumer
	var remembered instanceBinding
	var hasRemembered bool
	if evt.Owner.IsComplete() {
		instance = l.instances[evt.Owner]
		remembered, hasRemembered = l.instanceBindings[evt.Owner]
	}
	l.mu.Unlock()
	var flow *plugin.Flow
	promptVersion := ""
	var bound *state.AgentBinding
	if instance != nil {
		bound = instance.binding()
	}
	if bound != nil {
		flow = bound.Flow
		promptVersion = bound.PromptSource.Version
	} else if hasRemembered {
		flow = remembered.flow
		promptVersion = remembered.promptVersion
	}
	if flow == nil {
		if pipelines != nil {
			observedFlow, err := pipelines(agentID)
			if err != nil {
				l.publish(view.Presentation{Fact: evt.Key, Gaps: []view.ObservationGap{{
					Plugin: factPipelineName,
					Fact:   evt.Key,
					Err:    err,
				}}})
				return
			}
			flow = observedFlow
		} else if bindings != nil {
			if binding, err := bindings.Get(agentID); err == nil {
				flow = binding.Flow
				if promptVersion == "" {
					promptVersion = binding.PromptSource.Version
				}
			}
		}
	}
	if flow == nil {
		return
	}
	if promptVersion == "" && bindings != nil {
		if binding, err := bindings.Get(agentID); err == nil {
			promptVersion = binding.PromptSource.Version
		}
	}
	observation := l.factObservationOfWithHeader(agentID, evt, promptVersion, seq, payloadSHA256)
	if err := flow.Observe(ctx, observation); err != nil {
		l.noteRecordingLoss("fact-observer", string(evt.Key), err)
		l.publish(view.Presentation{Fact: evt.Key, Gaps: []view.ObservationGap{{
			Plugin: factPipelineName,
			Fact:   evt.Key,
			Err:    err,
		}}})
		return
	}
	l.publish(view.Presentation{Fact: evt.Key})
	consumerDebug("tagent: consumer after-pass agent=%s fact=%s", agentID, evt.Key)
}

// rememberObservedLocked records one observed fact identity in the bounded
// window, evicting the oldest identity once the window is full.
func (l *Loop) rememberObservedLocked(key event.EventID) {
	l.observed[key] = struct{}{}
	if len(l.observedOrder) < observedWindow {
		l.observedOrder = append(l.observedOrder, key)
		return
	}
	if l.observedNext >= len(l.observedOrder) {
		l.observedNext = 0
	}
	delete(l.observed, l.observedOrder[l.observedNext])
	l.observedOrder[l.observedNext] = key
	l.observedNext = (l.observedNext + 1) % observedWindow
}

func (l *Loop) factObservationOfWithHeader(agentID event.AgentID, evt event.Event, promptVersion string, seq int64, payloadSHA256 string) plugin.FactObservation {
	scope := evt.Owner
	if !scope.IsComplete() {
		if evt.Target.IsComplete() {
			scope = evt.Target
		} else if evt.Source.IsComplete() {
			scope = evt.Source
		}
	}
	meta := make(map[string]string, len(evt.Meta))
	for key, value := range evt.Meta {
		meta[key] = value
	}
	observedAgent := agentID
	if observedAgent == "" {
		observedAgent = scope.AgentID
	}
	body := eventBodyOf(evt)
	if payloadSHA256 == "" && len(body) > 0 {
		sum := sha256.Sum256(body)
		payloadSHA256 = hex.EncodeToString(sum[:])
	}
	return plugin.FactObservation{
		Scope: scope,
		Record: plugin.CommittedFact{
			ID:            evt.Key,
			Seq:           seq,
			Timestamp:     evt.Timestamp,
			Type:          evt.Type,
			PayloadSHA256: payloadSHA256,
			BodyLen:       int64(len(body)),
			Summary:       evt.Meta[event.MetaKeyEventSummary],
			Meta:          meta,
			Body:          body,
		},
		AgentID:       observedAgent,
		SessionID:     scope.SessionID,
		DecisionID:    evt.DecisionID,
		PromptVersion: promptVersion,
	}
}

// eventBody is the committed event body schema the observation payload encodes
// under, field for field identical to memory.EventBody.
type eventBody struct {
	Key          event.EventID      `json:"key"`
	Type         string             `json:"type"`
	Timestamp    int64              `json:"timestamp"`
	Owner        event.Address      `json:"owner"`
	Format       string             `json:"format"`
	Meta         map[string]string  `json:"meta,omitempty"`
	Message      model.Message      `json:"message"`
	Source       event.Address      `json:"source"`
	Target       event.Address      `json:"target"`
	InvocationID event.InvocationID `json:"invocation_id,omitempty"`
	TaskID       event.TaskID       `json:"task_id,omitempty"`
	InstanceID   event.InstanceID   `json:"instance_id,omitempty"`
	EpisodeID    event.EpisodeID    `json:"episode_id,omitempty"`
	DecisionID   event.DecisionID   `json:"decision_id,omitempty"`
	AttemptID    event.AttemptID    `json:"attempt_id,omitempty"`
	CallID       string             `json:"call_id,omitempty"`
	ApprovalID   string             `json:"approval_id,omitempty"`
}

// eventBodyOf encodes one committed event under the canonical body schema.
func eventBodyOf(evt event.Event) []byte {
	meta := make(map[string]string, len(evt.Meta))
	for key, value := range evt.Meta {
		meta[key] = value
	}
	body, err := json.Marshal(eventBody{
		Key:          evt.Key,
		Type:         evt.Type,
		Timestamp:    evt.Timestamp.UnixMilli(),
		Owner:        evt.Owner,
		Format:       eventBodyFormat,
		Meta:         meta,
		Message:      evt.Message,
		Source:       evt.Source,
		Target:       evt.Target,
		InvocationID: evt.InvocationID,
		TaskID:       evt.TaskID,
		InstanceID:   evt.InstanceID,
		EpisodeID:    evt.EpisodeID,
		DecisionID:   evt.DecisionID,
		AttemptID:    evt.AttemptID,
		CallID:       evt.CallID,
		ApprovalID:   evt.ApprovalID,
	})
	if err != nil {
		return nil
	}
	return body
}

// SetFactCommit attaches the commit face the loop commits the facts it produces
// through — the ready input of a range, the output of a drive and the settled
// delivery of a call — so every one of them lands in the one ledger of the run
// and is observed back as it committed. A nil face keeps the loop committing
// nothing of its own. The setter is separate from the constructor so the
// declared construction shape of the loop stays as it is.
func (l *Loop) SetFactCommit(commit FactCommit) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.commit = commit
}

// SetFactCommitter attaches the commit face that answers assigned headers and freshness.
func (l *Loop) SetFactCommitter(fn FactCommitter) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.committer = fn
}

// SetTaskLedger attaches the single-ledger DelegationTasks face used to read
// PendingReflow entries (including StatusInterrupted recovery records) and
// commit TaskConsumed facts.
func (l *Loop) SetTaskLedger(tasks DelegationTasks) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.taskLedger = tasks
}

// taskLedgerOf reports the attached single-ledger task face, or nil when unwired.
func (l *Loop) taskLedgerOf() DelegationTasks {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.taskLedger
}

// taskReflowText renders one settled task entry for parent-session reflow.
func taskReflowText(entry task.TaskEntry) string {
	text := fmt.Sprintf("tagent: task %s %s", entry.TaskID, entry.Status.String())
	if body := strings.TrimSpace(entry.ResultText); body != "" {
		text += "\nresult:\n" + body
	}
	return text
}

// reflowPendingTasks consumes settled unconsumed tasks owned by inv.Address
// from the single task ledger and returns their reflow events.
func (l *Loop) reflowPendingTasks(ctx context.Context, inv Invocation) []event.Event {
	ledger := l.taskLedgerOf()
	if ledger == nil || !inv.Address.IsComplete() {
		return nil
	}
	pending := ledger.PendingReflow(inv.Address)
	if len(pending) == 0 {
		return nil
	}
	out := make([]event.Event, 0, len(pending))
	for _, entry := range pending {
		consumedKey := event.EventID("task-consumed-" + string(entry.TaskID))
		if err := ledger.Consume(ctx, inv.Address, entry.TaskID, consumedKey); err != nil {
			consumerWarn("tagent: task reflow consume failed task=%s err=%v", entry.TaskID, err)
			continue
		}
		out = append(out, event.Event{
			Key:       consumedKey,
			Type:      event.TypeFeedback,
			Timestamp: time.Now(),
			Meta: map[string]string{
				event.MetaKeyTriggerSource: "task",
				event.MetaKeyTaskID:        string(entry.TaskID),
			},
			Message:      model.Message{Role: model.RoleUser, Content: taskReflowText(entry)},
			Owner:        inv.Address,
			Source:       inv.Address,
			Target:       inv.Address,
			InvocationID: inv.InvocationID,
			InstanceID:   l.instance,
			TaskID:       entry.TaskID,
		})
	}
	return out
}

// SetRequestFace attaches the request-boundary face this loop assembles each
// decision's request prefix through: the fixed file contents, the loaded skill
// bodies and the replayed projection of the session chain. A nil face keeps
// every request at its transcript alone. The setter is separate from the
// constructor so the declared construction shape of the loop stays as it is.
func (l *Loop) SetRequestFace(face RequestFace) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.boundary = face
}

// effectiveConfigModel is the optional model capability that reports the
// generation configuration its provider will actually receive for one request:
// a model that declares host-side sampling fills the parameters the request
// itself leaves unset. A model beside no such declaration is asked nothing and
// the request keeps the configuration it was built with.
type effectiveConfigModel interface {
	// EffectiveGenerationConfig reports the configuration the provider receives.
	EffectiveGenerationConfig(request *model.Request) model.GenerationConfig
}

// withEffectiveConfig returns the request as the provider will receive it: a
// model that reports an effective configuration replaces the one the request was
// built with, so the request evidence fixed before the call states the values
// the provider really runs under. The request a model does not report one for is
// returned as it stands.
func withEffectiveConfig(request model.Request, serving model.Model) model.Request {
	reporting, ok := serving.(effectiveConfigModel)
	if !ok {
		return request
	}
	request.GenerationConfig = reporting.EffectiveGenerationConfig(&request)
	return request
}

// beginWriter registers one production of this loop that is starting now and
// answers the confirmation that closes its registration. The ledger is the
// loop's own: a production of a loop is not a task, so the registration names
// the production and mints no identity the task account would have to carry.
func (l *Loop) beginWriter(name string) func() {
	l.mu.Lock()
	writers := l.writers
	l.mu.Unlock()
	return writers.Begin(name)
}

// requestBoundary assembles the request-boundary material of one decision
// through the attached face, or returns an empty view while no face is
// attached: the request then runs on its transcript alone. The boundary of a
// closing round is marked as such, so the face reads the round a request is.
func (l *Loop) requestBoundary(ctx context.Context, inv Invocation, binding state.AgentBinding, final bool) (BoundaryView, error) {
	l.mu.Lock()
	face := l.boundary
	l.mu.Unlock()
	if face == nil {
		return BoundaryView{}, nil
	}
	return face(ctx, RequestBoundary{
		Agent:      inv.Address.AgentID,
		Chain:      RequestChain{Address: inv.Address},
		Binding:    binding,
		FinalRound: final,
	})
}

// assembledRequest assembles the one request a decision sends through the
// attached boundary face: the fixed prompt and skill bodies the face reads
// fresh at this boundary, the projection of the session chain bounded by the
// projection's assembly limit, the transcript behind them and the dynamic
// section the request closes with. The request leaves whole: the assembly
// bound trims the projection it presents, never the request it belongs to.
func (l *Loop) assembledRequest(ctx context.Context, inv Invocation, consumed []event.EventID, binding state.AgentBinding, decisionID event.DecisionID, round decisionRound, transcript []model.Message, tools map[string]trpctool.Tool, toolOrder []string) (BoundaryView, model.Request, error) {
	view, err := l.requestBoundary(ctx, inv, binding, round.final)
	if err != nil {
		return BoundaryView{}, model.Request{}, err
	}
	base := make([]model.Message, 0, len(view.Messages)+len(transcript)+1)
	base = append(base, view.Messages...)
	base = append(base, transcript...)
	if round.final {
		base = append(base, model.Message{Role: model.RoleUser, Content: round.prompt})
	}
	segments, version, skillNames, err := l.dynamicRequestMaterial(ctx, inv.Address, binding)
	if err != nil {
		return BoundaryView{}, model.Request{}, err
	}
	if strings.TrimSpace(view.DynamicSystem) != "" {
		segments = append(segments, view.DynamicSystem)
	}
	for _, fact := range l.sessionFacts(inv.Address) {
		if fact.Meta[delegatedPartMeta] == delegatedPartInstruction && fact.Message.Role == model.RoleSystem {
			if content := strings.TrimSpace(fact.Message.Content); content != "" {
				segments = append(segments, content)
			}
		}
	}
	base, segments = collapseSystemMessages(base, segments)
	if version == "" {
		version = view.PromptVersion
	}
	mergedSkills := mergeSkillNames(view.VisibleSkills, skillNames)
	modelName := ""
	meta := map[string]string{"prompt_version": version}
	if binding.Model != nil {
		modelName = strings.TrimSpace(binding.Model.Info().Name)
		if modelName != "" {
			meta["model"] = modelName
		}
	}
	if len(mergedSkills) > 0 {
		meta["visible_skills"] = strings.Join(mergedSkills, ",")
	}
	if inputIDs := collectInputEventIDs(consumed, inv.Ready); len(inputIDs) > 0 {
		if encodedInputs, encErr := json.Marshal(inputIDs); encErr == nil {
			meta[event.MetaKeyInputEvents] = string(encodedInputs)
		}
	}
	toolDecls := make([]*trpctool.Declaration, 0, len(toolOrder))
	for _, name := range toolOrder {
		if tool := tools[name]; tool != nil {
			if decl := tool.Declaration(); decl != nil {
				toolDecls = append(toolDecls, decl)
			}
		}
	}
	sampling := withEffectiveConfig(model.Request{}, binding.Model).GenerationConfig
	payload, verdict, err := l.AssembleRequest(ctx, AssembleRequest{
		Address:          inv.Address,
		DecisionID:       decisionID,
		Model:            modelName,
		Binding:          binding,
		Messages:         base,
		DynamicSystem:    segments,
		Tools:            toolOrder,
		ToolDeclarations: toolDecls,
		Sampling:         sampling,
		Meta:             meta,
	})
	if err != nil {
		return BoundaryView{}, model.Request{}, fmt.Errorf("tagent: assemble the request: %w", err)
	}
	if verdict.Kind == plugin.VerdictHold {
		verdict = l.resolveRequestHold(ctx, inv, payload, verdict)
		if !verdict.IsAllow() {
			if auditErr := l.commitBlockedRequest(ctx, inv, decisionID, verdict); auditErr != nil {
				return BoundaryView{}, model.Request{}, fmt.Errorf("%w: %v", ErrRequestRefused, auditErr)
			}
			if verdict.Ref != "" {
				return BoundaryView{}, model.Request{}, fmt.Errorf("%w: %s ref=%q", ErrRequestRefused, verdict.String(), verdict.Ref)
			}
			return BoundaryView{}, model.Request{}, fmt.Errorf("%w: %s", ErrRequestRefused, verdict.String())
		}
	}
	if !verdict.IsAllow() {
		return BoundaryView{}, model.Request{}, fmt.Errorf("%w: %s", ErrRequestRefused, verdict.String())
	}
	messages, finalSegments := collapseSystemMessages(payload.Messages, payload.DynamicSystem)
	dynamic := joinDynamicSystem(finalSegments)
	if dynamic != "" {
		messages = append(messages, model.Message{Role: model.RoleSystem, Content: dynamic})
	}
	filteredTools := make(map[string]trpctool.Tool, len(payload.Tools))
	filteredOrder := make([]string, 0, len(payload.Tools))
	seenTool := make(map[string]bool, len(payload.Tools))
	for _, name := range payload.Tools {
		if name == "" || seenTool[name] {
			continue
		}
		tool, exists := tools[name]
		if !exists || tool == nil {
			continue
		}
		seenTool[name] = true
		filteredTools[name] = tool
		filteredOrder = append(filteredOrder, name)
	}
	outView := BoundaryView{
		Messages:      view.Messages,
		DynamicSystem: dynamic,
		PromptVersion: version,
		VisibleSkills: mergedSkills,
	}
	return outView, model.Request{
		Messages:         messages,
		Tools:            filteredTools,
		ToolOrder:        filteredOrder,
		GenerationConfig: payload.Sampling,
	}, nil
}

// collectInputEventIDs returns the ordered, deduplicated non-empty input event
// identities across consumed keys and ready events.
func collectInputEventIDs(consumed []event.EventID, ready []event.Event) []event.EventID {
	out := make([]event.EventID, 0, len(consumed)+len(ready))
	seen := make(map[event.EventID]bool, len(consumed)+len(ready))
	for _, id := range consumed {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, evt := range ready {
		if evt.Key == "" || seen[evt.Key] {
			continue
		}
		seen[evt.Key] = true
		out = append(out, evt.Key)
	}
	return out
}

// RecordingLoss is one training record a production point could not write:
// the record kind and the identity it belonged to beside the named failure
// that stopped the write. A loss is counted here — never silently dropped —
// and never carried into the model decision: recording is observation, not
// execution.
type RecordingLoss struct {
	// Kind names the record kind the failed write belonged to: "episode",
	// "decision" or "attempt".
	Kind string
	// ID is the identity of the record the failed write belonged to.
	ID string
	// Err is the named failure that stopped the write.
	Err error
}

// NoteRecordingLoss records one observation or training write failure on the
// loop's bounded loss ledger.
func (l *Loop) NoteRecordingLoss(kind, id string, cause error) {
	l.noteRecordingLoss(kind, id, cause)
}

// noteRecordingLoss counts one record the production point could not write,
// beside the named failure that stopped the write.
func (l *Loop) noteRecordingLoss(kind, id string, cause error) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.losses) >= maxRecordingLosses {
		excess := len(l.losses) - maxRecordingLosses + 1
		copy(l.losses, l.losses[excess:])
		clear(l.losses[len(l.losses)-excess:])
		l.losses = l.losses[:len(l.losses)-excess]
	}
	l.losses = append(l.losses, RecordingLoss{Kind: kind, ID: id, Err: cause})
}

// RecordingLosses reports the training records the production points could not
// write, in arrival order, each beside its record identity and the named
// failure that stopped the write. The account is the explicit gap ledger of
// the run: nothing the recorder refused is silently forgotten here.
func (l *Loop) RecordingLosses() []RecordingLoss {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]RecordingLoss(nil), l.losses...)
}

// PresentationSink consumes the After pass presentation of one committed fact:
// the views its presenters rendered beside the visible gaps its failed
// observers left. The sink is the read-out face the presentation is handed to —
// the inspection face of the run — while the loop keeps the committed fact
// itself and never retracts it for anything this presentation carries.
type PresentationSink func(presentation view.Presentation)

// SetConsumers assigns the loop's only Consumer set during assembly and returns
// the actual current set. The first non-nil set wins; later replacement or clearing
// does not change it. A loop with no assigned set mounts one on first resident use,
// while a backflow beside no current set only parks its result and never mounts one.
func (l *Loop) SetConsumers(consumers *Consumers) *Consumers {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.consumers == nil && consumers != nil {
		l.consumers = consumers
		if l.deliveryPending != nil {
			consumers.SetDeliveryPending(l.deliveryPending)
		}
	}
	return l.consumers
}

// SetDeliveryPending registers the predicate the idle reaper reads before it
// reclaims an address, and applies it to the set this loop already drives. The
// assembly registers it: the obligation state lives there, and the consumer
// registry only asks. A nil predicate clears the registration.
func (l *Loop) SetDeliveryPending(pending func(event.Address) bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.deliveryPending = pending
	held := l.consumers
	l.mu.Unlock()
	if held != nil {
		held.SetDeliveryPending(pending)
	}
}

// drivingSet reports the consumption loops that drive the addresses of this loop's
// ranges: the set a host attached, or the set this loop mounted for itself, and none
// beside a loop that runs neither. The read mounts nothing — a settled backflow wakes
// the set that already drives its range and never starts one of its own to wake.
func (l *Loop) drivingSet() *Consumers {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.drivingSetLocked()
}

// drivingSetLocked reports the set that drives this loop's addresses under the lock
// the mount and the attach take.
func (l *Loop) drivingSetLocked() *Consumers {
	return l.consumers
}

// residentOf reports the consumption loops this loop drives delegated turns on:
// the set attached to it, or the set it mounts for itself when none is attached.
//
// The set mounted here is the loop's own, so a run assembled beside no host still
// drives every delegated execution site on a resident instance of that site. Once
// mounted, this same current set also receives the settled backflow of its ranges.
func (l *Loop) residentOf() *Consumers {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.residentLocked()
}

// residentLocked reports the set this loop drives its resident addresses through,
// mounting its own beside no attached one, under the lock the mount and the attach
// take.
func (l *Loop) residentLocked() *Consumers {
	if l.consumers == nil {
		l.consumers = NewConsumers(l, context.Background(), nil)
	}
	return l.consumers
}

// StopResidents ends the loop's one current Consumer set: no further instance mounts,
// each flying segment is answered by cancellation, and its inputs stay on the chain
// for restart. The current set remains as the stopped tombstone. No Loop lock is held
// while joining consumers, so a Consumer tool may synchronously re-enter WakeAddress.
func (l *Loop) StopResidents() {
	if l == nil {
		return
	}
	l.mu.Lock()
	resident := l.residentLocked()
	l.mu.Unlock()
	resident.Stop()
}

// StopResidentsWithin ends the loop's one current Consumer set inside the named
// deadline: the set is marked first — no further instance mounts and no context
// of a flying loop is cancelled by the mark itself, so each loop finishes the
// work it holds and ends on its own — and the join that follows waits for those
// exits under the same deadline. A budget that arrives while loops still run
// cancels each remaining loop and answers their addresses unsettled in
// deterministic order without blocking on a loop that ignores cancellation, so
// the close returns inside its budget. A zero deadline joins without one.
func (l *Loop) StopResidentsWithin(deadline time.Time) []string {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	resident := l.residentLocked()
	l.mu.Unlock()
	resident.markStopped()
	return resident.awaitStopped(deadline)
}

// instanceFor answers the one consumption instance of one address, mounting it
// through the given set when this loop carries none: the registry of this loop, not
// the map of a set, is what answers "one instance per address".
//
// - An address this loop already drives answers the instance it carries, whatever set asks: a second set never starts a second driver of the same decisions.
// - A loop that already drives its addresses through one set mounts through that set alone: a second set answers no instance instead of opening a driver the close of this loop would not stop, and never takes an instance another set already mounted.
// - A loop beside no driving set mounts through whichever set asks first, exactly as a set assembled over a loop by a test or an embedder always could.
// - The chain is read for the cursor of a fresh instance outside the registry lock, so the mount never reads the chain under the lock it answers the registry by.
// - A quiet mount marks a fresh instance for a delegated batch: see Consumers.mount.
func (l *Loop) instanceFor(addr event.Address, cs *Consumers, quiet bool, bound *state.AgentBinding) *Consumer {
	l.mu.Lock()
	if cs == nil {
		l.mu.Unlock()
		return nil
	}
	if l.consumers == nil {
		l.consumers = cs
	}
	if l.currentStoppedLocked() {
		l.mu.Unlock()
		return nil
	}
	if instance, held := l.instances[addr]; held {
		if bound != nil {
			instance.mu.Lock()
			needsRemember := false
			if instance.bound == nil {
				instance.bound = bound
				needsRemember = true
			}
			instance.mu.Unlock()
			if needsRemember {
				l.rememberInstanceBindingLocked(addr, bound)
			}
		}
		l.mu.Unlock()
		return instance
	}
	if l.consumers != cs {
		l.mu.Unlock()
		return nil
	}
	l.mu.Unlock()
	cursor := lastOutputOf(l.sessionFacts(addr))
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.currentStoppedLocked() {
		return nil
	}
	if instance, held := l.instances[addr]; held {
		if bound != nil {
			instance.mu.Lock()
			needsRemember := false
			if instance.bound == nil {
				instance.bound = bound
				needsRemember = true
			}
			instance.mu.Unlock()
			if needsRemember {
				l.rememberInstanceBindingLocked(addr, bound)
			}
		}
		return instance
	}
	if l.consumers != cs {
		return nil
	}
	instance := cs.mountLocked(l, addr, cursor, quiet, bound)
	if instance == nil {
		return nil
	}
	l.instances[addr] = instance
	if bound != nil {
		l.rememberInstanceBindingLocked(addr, bound)
	}
	return instance
}

// currentStoppedLocked reads the one current set's terminal marker. Existing
// instances and fresh mounts both pass this check before any input is accepted.
func (l *Loop) currentStoppedLocked() bool {
	if l.consumers == nil {
		return false
	}
	l.consumers.mu.Lock()
	defer l.consumers.mu.Unlock()
	return l.consumers.stopped
}

// forgetInstance drops one ended instance from the registry and from the set that
// mounted it, so the address that mounts next is a new driver instead of the dead
// one this loop left behind.
func (l *Loop) forgetInstance(c *Consumer) {
	if c == nil {
		return
	}
	l.mu.Lock()
	if held, ok := l.instances[c.addr]; ok && held == c {
		delete(l.instances, c.addr)
	}
	l.mu.Unlock()
	c.set.forget(c)
}

// forgetInstancesOf drops every instance the named set mounted: the stop of a set
// answers no address of its own, so the registry never names a driver that ended.
func (l *Loop) forgetInstancesOf(cs *Consumers) {
	if cs == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for addr, instance := range l.instances {
		if instance.set == cs {
			delete(l.instances, addr)
		}
	}
}

// DelegatedInput is what one delegated turn hands the resident instance of its
// execution site: the site, the binding its decisions run on, the instruction it runs
// under, the materials the task reads from and the request it starts from.
type DelegatedInput struct {
	// Site is the execution address the delegated turn runs in.
	Site event.Address
	// Binding is the binding the decisions of that site run on: the assembled
	// sub-agent's own material, never a generation held for a declared agent.
	Binding state.AgentBinding
	// Instruction is the instruction the turn runs under; empty declares none.
	Instruction string
	// Request is the task this event states: the direct content of the task
	// fact that closes the delegated input batch and drives the round.
	Request string
	// Materials are the source events the task reads from, resolved by the
	// caller: the framework projects each into the site's chain as the material
	// the round receives, and a source the call could not resolve stands here as
	// none. The consuming agent stays unaware of the resolution.
	Materials []event.Event
	// Ancestors lists the active delegation ancestor chain handed to the site.
	Ancestors []string
	// declaration is the resolved declaration of the turn as its caller rendered
	// it: opaque JSON stamped on the task fact that closes the input batch, so a
	// re-entry after a restart rebuilds the assembly from the site's own chain
	// instead of holding a second durable copy of it in process memory. It is
	// framework metadata, not a face of the input, so it stays unexported.
	declaration []byte
}

// DelegatedAnswer is the outcome of one delegated round as its execution site reported
// it: the body its last decision produced and the terminal it ended at.
type DelegatedAnswer struct {
	// Body is the assistant text the round ended on; empty when it produced none.
	Body string
	// Status is the terminal the delegated task reports.
	Status task.Status
	// Failure is the named cause a failed round ended at, empty otherwise.
	Failure string
}

// ErrDelegatedSiteIncomplete reports a delegated turn whose execution site names no
// complete agent session, so no resident instance could run it.
var ErrDelegatedSiteIncomplete = errors.New("agent: the delegated site names no complete agent session")

// ErrDelegatedInstanceUnavailable reports a delegated turn asked for while the loop
// carries no set of resident instances, or while the set already stopped.
var ErrDelegatedInstanceUnavailable = errors.New("agent: no resident instance is available for the delegated site")

// SubmitDelegated hands one delegated turn to the resident instance of its execution
// site and answers the segment that consumed it: the input commits at that site under
// the delegation lineage, the instance mounted with the binding the turn runs on is
// woken, and the round is the one that segment flies. The caller keeps the task face —
// admission, settle and notice stay where they are — and reads only what the turn
// produced.
// - The input commits as the site's own external input before the wake, so the segment the wake reads as its own material.
// - The answer is the chain the segment closed on: a body that never committed is a failed round rather than a copy kept beside the chain.
// - The body is the one the closing decision of that segment produced, never whatever the chain of the site ended at meanwhile: a second segment that closed beside this wait has no body of its own to lend.
// - A cancelled wait reports the cancelled terminal beside no error, so a closing run settles what it already admitted instead of leaving it owed. A wait the end of the loop answers is the same cancellation: the segment stays owed on the chain for the restart, and the round reports the terminal it really reached.
func (l *Loop) SubmitDelegated(ctx context.Context, in DelegatedInput) (DelegatedAnswer, error) {
	return l.submitDelegated(ctx, in, nil)
}

// SubmitDelegatedBeside hands one delegated turn to the resident instance of its site
// exactly as SubmitDelegated does, and reports the round's first commit beside it: the callback
// hears nil once the input has landed at the site, and the named cause of a turn that never
// landed. A caller that answers a delivery receipt uses it to answer only for a body that
// arrived, instead of answering before the input reached the chain the receipt claims.
//
// The report is the input's commit and nothing else: a round that lands its input and then
// fails still reported nil, because the body did arrive and what became of the round is its
// own terminal's to report.
func (l *Loop) SubmitDelegatedBeside(ctx context.Context, in DelegatedInput, started func(error)) (DelegatedAnswer, error) {
	return l.submitDelegated(ctx, in, started)
}

// submitDelegated is the one body of a delegated turn: the caller that reads only the answer
// and the caller that also has to hear the first commit share it, so a turn reports the same
// input, the same wake and the same terminal whichever way it was handed over.
//
// - The wake names every fact the batch committed beside the task, and the wait reads the task key alone, because the task is the identity of the round.
func (l *Loop) submitDelegated(ctx context.Context, in DelegatedInput, started func(error)) (DelegatedAnswer, error) {
	report := delegationStart(started)
	if !in.Site.IsComplete() {
		report(ErrDelegatedSiteIncomplete)
		return DelegatedAnswer{}, ErrDelegatedSiteIncomplete
	}
	consumers := l.residentOf()
	if consumers == nil {
		report(ErrDelegatedInstanceUnavailable)
		return DelegatedAnswer{}, ErrDelegatedInstanceUnavailable
	}
	in.Binding = l.resolveDelegatedBinding(in.Site, "", in.Binding)
	consumer := consumers.mount(in.Site, &in.Binding)
	if consumer == nil {
		report(ErrDelegatedInstanceUnavailable)
		return DelegatedAnswer{}, ErrDelegatedInstanceUnavailable
	}
	drive, taskKey, err := l.delegatedInputOf(ctx, in)
	if err != nil {
		report(err)
		return DelegatedAnswer{Status: task.StatusFailed, Failure: err.Error()}, err
	}
	report(nil)
	consumer.Drive(drive...)
	consumer.Wake()
	answer, waitErr := consumer.WaitAnswer(ctx, delegationWaitKeys(taskKey))
	if waitErr != nil {
		if ctx.Err() != nil || errors.Is(waitErr, ErrSegmentCancelled) {
			return DelegatedAnswer{Status: task.StatusCancelled}, nil
		}
		return DelegatedAnswer{Status: task.StatusFailed, Failure: waitErr.Error()}, waitErr
	}
	status, failure := delegatedTerminalOf(answer)
	return DelegatedAnswer{Body: answer.Body, Status: status, Failure: failure}, nil
}

// delegationStart reports the first commit of one delegated round, at most once: the input's
// commit is the one report a started round makes, and every early refusal reports the cause
// it never started for. The callback is read at most once because a round that reports its
// start and then fails reports the start, never a second, later answer to the same question.
func delegationStart(started func(error)) func(error) {
	if started == nil {
		return func(error) {}
	}
	var once sync.Once
	return func(err error) {
		once.Do(func() { started(err) })
	}
}

// delegatedInputOf commits the input of one delegated turn at its execution site
// as a batch of ordinary input facts, in the order the round reads them: the
// instruction it runs under lands first as a system message of its own, the
// sources the call handed over land beside it as the material projections their
// keys name, and the task the caller stated lands last as the fact that closes
// the batch. The framework assembles and the agent consumes; no fact of the
// batch is a second structure beside the chain, and the facts the batch already
// committed stay readable by key after a restart.
//
// The task is the only fact of the batch that starts a range: the delegated tool
// names the whole batch when it wakes the site (see submitDelegated), so a batch
// whose task never landed leaves its instruction and materials inert instead of
// driving half a round. Each part commits under the key its execution site
// derives, so a retried round lands no second fact while the next round carries
// its own input and its own fact.
//
// - The instruction commits once per site under a stable identity; a later round of the same site re-commits that identity and lands no second fact.
// - A material is the projection of one committed source event; its key derives from the source key, so a retried round lands no second projection and the same source is one material.
// - The task key derives from the execution site and the request, so a retried round of one input lands no second fact.
func (l *Loop) delegatedInputOf(ctx context.Context, in DelegatedInput) ([]event.EventID, event.EventID, error) {
	drive := make([]event.EventID, 0, 2+len(in.Materials))
	if strings.TrimSpace(in.Instruction) != "" {
		key, err := l.commitFactKey(ctx, in.Site.AgentID, l.delegatedFactOf(in.Site,
			delegatedPartInstruction, "",
			event.EventID("delegated-"+delegatedSiteStamp(in.Site)+"-instruction"),
			model.Message{Role: model.RoleSystem, Content: in.Instruction}, nil))
		if err != nil {
			return nil, "", err
		}
		if key != "" {
			drive = append(drive, key)
		}
	}
	for _, material := range in.Materials {
		if material.Key == "" {
			continue
		}
		message := material.Message
		if message.Role == "" {
			role, err := RoleOf(material.Type)
			if err != nil {
				return nil, "", err
			}
			message.Role = role
		}
		key, err := l.commitFactKey(ctx, in.Site.AgentID, l.delegatedFactOf(in.Site,
			delegatedPartMaterial, string(material.Key),
			event.EventID("delegated-"+delegatedSiteStamp(in.Site)+"-material-"+string(material.Key)),
			message, nil))
		if err != nil {
			return nil, "", err
		}
		if key != "" {
			drive = append(drive, key)
		}
	}
	var key event.EventID
	if in.Site.SessionID != "" {
		digest := sha256.Sum256([]byte(in.Request))
		key = event.EventID(fmt.Sprintf("delegated-%s-%x", in.Site.SessionID, digest[:8]))
	}
	taskEvt := l.delegatedFactOf(in.Site,
		delegatedPartTask, "", key, model.Message{Role: model.RoleUser, Content: in.Request}, in.declaration)
	ancestors := mergeUniqueStrings(in.Ancestors)
	if len(ancestors) == 0 {
		ancestors = mergeUniqueStrings(task.DelegationChainFromContext(ctx))
	}
	if len(ancestors) > 0 {
		encodedAncestors, err := json.Marshal(ancestors)
		if err != nil {
			return nil, "", fmt.Errorf("tagent: encode delegation ancestors: %w", err)
		}
		taskEvt.Meta[delegatedAncestorsMeta] = string(encodedAncestors)
	}
	committed, err := l.commitFactKey(ctx, in.Site.AgentID, taskEvt)
	if err != nil {
		return nil, "", err
	}
	if committed != "" {
		drive = append(drive, committed)
	}
	return drive, committed, nil
}

// delegatedFactOf projects one part of a delegated input batch onto the fact the
// site's chain commits: the site as owner, source and target, the delegation
// lineage beside the part the fact states, and the instance the round runs on.
// The parts of a batch are the material of one delegated round and never a
// host-facing delivery or a freshness fact.
//
// - The declaration travels on the task fact alone; the instruction and material facts stay material of the round.
func (l *Loop) delegatedFactOf(site event.Address, part, source string, key event.EventID, message model.Message, declaration []byte) event.Event {
	meta := map[string]string{
		event.MetaKeyTriggerSource: event.LineageDelegation,
		delegatedPartMeta:          part,
	}
	if source != "" {
		meta[delegatedSourceMeta] = source
	}
	if part == delegatedPartTask && len(declaration) > 0 {
		meta[event.MetaKeyDelegation] = string(declaration)
	}
	return event.Event{
		Type:       event.TypeExternalInput,
		Timestamp:  time.Now(),
		Key:        key,
		Message:    message,
		Owner:      site,
		Source:     site,
		Target:     site,
		InstanceID: l.instance,
		Meta:       meta,
	}
}

// delegationWaitKeys names the fact one delegated round waits on: the task key
// that closes its batch, or no key beside a loop that committed nothing.
func delegationWaitKeys(taskKey event.EventID) []event.EventID {
	if taskKey == "" {
		return nil
	}
	return []event.EventID{taskKey}
}

// delegatedTerminalOf reports the terminal one closed segment answers with: the
// reduction's own terminal when the segment ended on one, the named cause when it ended
// beside an error, and the settled outcome only when neither stands.
func delegatedTerminalOf(answer SegmentAnswer) (task.Status, string) {
	switch {
	case answer.Err != nil || answer.Turn.Terminal == model.KindFailed:
		failure := answer.Turn.Failure
		if failure == "" && answer.Err != nil {
			failure = answer.Err.Error()
		}
		return task.StatusFailed, failure
	case answer.Turn.Terminal == model.KindCancelled:
		return task.StatusCancelled, answer.Turn.Failure
	default:
		return task.StatusSettled, ""
	}
}

// modelFlight is the model decision one address runs: the range it serves and
// the identity of the decision itself.
type modelFlight struct {
	invocation event.InvocationID
	decision   event.DecisionID
}

// InFlightModel reports the model decision the consumption state of one address
// carries, or that no model request of that address is executing.
//
// The redline list (3 rules):
// report the decision this loop runs, never a decision another loop runs.
// report no flight once the decision of that address ended.
// Does not take a decision just to read it: the read starts nothing.
func (l *Loop) InFlightModel(addr event.Address) (event.InvocationID, event.DecisionID, bool) {
	if l == nil {
		return "", "", false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	flight, held := l.flight[addr]
	if !held {
		return "", "", false
	}
	return flight.invocation, flight.decision, true
}

// markModelInFlight records the decision one address is running and answers the
// release that clears it: the consumption state a reader sees is the decision
// the loop actually flies, and a released decision leaves no flight behind.
func (l *Loop) markModelInFlight(addr event.Address, invocation event.InvocationID, decision event.DecisionID) func() {
	l.mu.Lock()
	if l.flight == nil {
		l.flight = map[event.Address]modelFlight{}
	}
	l.flight[addr] = modelFlight{invocation: invocation, decision: decision}
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if flight, held := l.flight[addr]; held && flight.decision == decision {
			delete(l.flight, addr)
		}
	}
}

// publish hands one After pass presentation to the attached sink, or drops the
// presentation while no sink is attached: the drop is the presentation's own,
// and the committed fact it was rendered from stays untouched.
func (l *Loop) publish(presentation view.Presentation) {
	l.mu.Lock()
	sink := l.present
	l.mu.Unlock()
	if sink != nil {
		sink(presentation)
	}
}

// decideOn runs one model decision over the range's transcript: it takes the
// session decision slot, borrows the generation effective at this moment,
// assembles the native request, reduces the model stream to its single terminal
// through the model package's only reduction entry, and then admits every tool
// call of that terminal through the task wrapper. The decision slot is held
// only while the model decision is in flight; a tool call admitted here runs as
// a background task and holds no slot.
// - One decision boundary is one observable model attempt: a retry hidden below this boundary never mints a second attempt identity.
// - The model view is fixed before the request starts and is never rebuilt from the options of a finished call.
// - The model entry error is presented with failure polarity through the same reduction: a synthesized failure response is reduced like any stream, so the terminal judgement stays in the model package alone.
// - The model decision reached its terminal: the session slot is free again while the admitted tools run as background tasks.
// - The handle is released once the work the decision set in motion has ended, never because a newer generation was published meanwhile.
// - The model production of one decision is watched beside its invocation identity and confirms its stop when the reduction really ended.
// - The closing round marks its request on the boundary, carries the closing instruction after the transcript, runs under the short closing timeout and admits none of the calls it issues.
// - The fuses of one decision are read off the declaration before the dispatch: the ruling judges the calls a response issues, not the usage that lands after the dispatch.
// - The environment block the boundary rendered trails the request as its last message, behind the transcript and the closing instruction, so the dynamic material never enters the prefix.
// decideOn runs one decision of an address whose material names the binding it decides
// on: the execution site of a delegated turn decides on the binding the caller resolved
// for it, and never on a generation a published declaration holds.
func (l *Loop) decideOn(ctx context.Context, inv Invocation, consumed []event.EventID, transcript []model.Message, round decisionRound, bound *state.AgentBinding) (Decision, model.Outcome, []model.Message, []admittedCall, error) {
	return l.decideWith(ctx, inv, consumed, transcript, round, bound)
}

// decideWith is the one decision body both entries run: the handle is the named binding
// when the material names one and the generation the borrowing face serves at this
// moment otherwise.
// - The request reads the session-scoped tool face: reflection-only tools stay visible to the dedicated reflection session alone, and no entry turn carries them.
func (l *Loop) decideWith(ctx context.Context, inv Invocation, consumed []event.EventID, transcript []model.Message, round decisionRound, bound *state.AgentBinding) (Decision, model.Outcome, []model.Message, []admittedCall, error) {
	if round.final {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, round.timeout)
		defer cancel()
	}
	decisionID := l.nextDecisionID(inv)
	release := l.markModelInFlight(inv.Address, inv.InvocationID, decisionID)
	defer release()
	if err := l.occupy(ctx, inv, decisionID); err != nil {
		return Decision{}, model.Outcome{}, nil, nil, err
	}
	binding, err := l.decisionHandle(ctx, inv, bound)
	if err != nil {
		_ = l.slots.Vacate(inv.Address, l.instance, inv.InvocationID)
		return Decision{}, model.Outcome{}, nil, nil, err
	}

	tools, toolOrder := state.ToolFace(binding, inv.Address.SessionID)
	outView, req, err := l.assembledRequest(ctx, inv, consumed, binding, decisionID, round, transcript, tools, toolOrder)
	if err != nil {
		_ = l.slots.Vacate(inv.Address, l.instance, inv.InvocationID)
		return Decision{}, model.Outcome{}, nil, nil, err
	}
	callable := make(map[string]trpctool.CallableTool, len(req.Tools))
	for name, tool := range req.Tools {
		if native, ok := tool.(trpctool.CallableTool); ok {
			callable[name] = native
		}
	}
	req = withEffectiveConfig(req, binding.Model)
	ruling := l.rulingOf(inv.Address.AgentID)

	production := l.beginWriter("model:" + string(decisionID))
	var productionOnce, vacateOnce sync.Once
	stopProduction := func() { productionOnce.Do(production) }
	defer stopProduction()
	vacateSlot := func() { vacateOnce.Do(func() { _ = l.slots.Vacate(inv.Address, l.instance, inv.InvocationID) }) }
	defer vacateSlot()
	started := time.Now()
	stream, entryErr := binding.Model.GenerateContent(ctx, &req)
	if entryErr != nil {
		stream = failedStream(entryErr)
	}
	observeModel := binding.Flow != nil && binding.Flow.ModelObserve != nil
	var stopObserve func() (int, string, model.Response)
	if observeModel {
		stream, stopObserve = observeModelStream(ctx, stream)
	}
	outcome := model.ReduceChannel(ctx, stream, nil)
	if observeModel {
		responsesCount, servedModel, lastResp := stopObserve()
		observedResp := lastResp
		if outcome.Body != nil {
			observedResp = *outcome.Body
			if outcome.Body.Model != "" {
				servedModel = outcome.Body.Model
			}
		}
		if responsesCount == 0 && len(outcome.Trace) > 0 {
			responsesCount = len(outcome.Trace)
		}
		modelName := ""
		if binding.Model != nil {
			modelName = strings.TrimSpace(binding.Model.Info().Name)
		}
		errText := ""
		if cause := outcome.Cause(); cause != nil {
			errText = cause.Error()
		} else if outcome.Kind == model.KindCancelled && ctx.Err() != nil {
			errText = ctx.Err().Error()
		}
		if obsErr := binding.Flow.ModelObserve(context.WithoutCancel(ctx), plugin.ModelObservation{
			Address:       inv.Address,
			AgentID:       inv.Address.AgentID,
			InvocationID:  inv.InvocationID,
			EpisodeID:     episodeOfReady(inv.Ready),
			DecisionID:    decisionID,
			AttemptID:     event.AttemptID("attempt-" + string(decisionID)),
			Model:         modelName,
			ModelVersion:  servedModel,
			PromptVersion: outView.PromptVersion,
			Response:      observedResp,
			Usage:         outcome.Usage,
			Terminal:      outcome.Kind.String(),
			Error:         errText,
			Responses:     responsesCount,
			Latency:       time.Since(started),
			Timestamp:     time.Now().UTC(),
		}); obsErr != nil {
			l.noteRecordingLoss("model-observer", string(decisionID), obsErr)
		}
	}
	stopProduction()
	consumerDebug("tagent: consumer decision invocation=%s decision=%s terminal=%s calls=%d closing=%t",
		inv.InvocationID, decisionID, outcome.Kind, len(callsOf(outcome)), round.final)

	decision := Decision{
		DecisionID:   decisionID,
		InvocationID: inv.InvocationID,
		Binding:      binding,
		Request:      req,
		Terminal:     outcome.Kind,
	}
	vacateSlot()

	var receipts []model.Message
	var running []admittedCall
	if outcome.Kind == model.KindCompleted && outcome.Body != nil && outcome.Body.IsToolCallResponse() {
		if round.final {
			receipts = refuseClosingCalls(callsOf(outcome))
		} else {
			if commitErr := l.commitCalls(ctx, inv, decision, outcome); commitErr != nil {
				return decision, outcome, nil, nil, commitErr
			}
			receipts, running, err = l.dispatch(ctx, inv, decision, callsOf(outcome), callable, ruling)
			if err != nil {
				return decision, outcome, nil, nil, err
			}
		}
	}
	l.noteClosedDecision(inv.InvocationID, round)
	return decision, outcome, receipts, running, nil
}

// noteClosedDecision records one decision that ended successfully as a field of
// the turn its range closes on: the number of decisions the turn ran and, when
// this decision was the closing round, the reason that round ran. A decision
// that ended beside an error is recorded by nothing: the range it would have
// committed closes without an output fact.
func (l *Loop) noteClosedDecision(invocationID event.InvocationID, round decisionRound) {
	in := l.intakeFor(invocationID)
	in.mu.Lock()
	defer in.mu.Unlock()
	in.decisions++
	if round.final {
		in.finalRound = round.reason
	}
}

// decisionHandle reports the binding handle one decision runs on: the binding the
// material named for the address when it names one — held as it stands, for an address
// no published generation serves — and the generation the borrowing face serves at this
// moment otherwise. A bound handle carrying no flow falls back to the flow the agent
// declares so governance never runs bare.
func (l *Loop) decisionHandle(ctx context.Context, inv Invocation, bound *state.AgentBinding) (state.AgentBinding, error) {
	if err := ctx.Err(); err != nil {
		return state.AgentBinding{}, err
	}
	if bound != nil {
		handle := *bound
		if handle.Flow == nil {
			handle.Flow = l.flowForAgent(inv.Address.AgentID)
		}
		return handle, nil
	}
	if l.bindings == nil {
		return state.AgentBinding{}, state.ErrBindingHolderMissing
	}
	handle, err := l.bindings.Get(inv.Address.AgentID)
	if err != nil {
		return state.AgentBinding{}, err
	}
	if handle.Flow == nil {
		handle.Flow = l.flowForAgent(inv.Address.AgentID)
	}
	return handle, nil
}

// dispatch admits every tool call of one decision through the task wrapper of
// the borrowed generation and answers each call with the single receipt of its
// admission as the paired tool message of that call. The admission loop admits
// every call first, and the drive ends beside the receipts it answered — the
// settled result of each admitted call returns as the event the follow-up
// decision the settle path fires reads, never as a synchronous response this
// dispatch waits for.
// - The plugin pipeline of the borrowed generation runs its one Before pass per call before that call is admitted, and its After pass only over facts whose canonical commit already happened.
// - The pipeline is assembled from the instances of that generation: every declared port dispatches its instance exactly as NewFlow dispatches it, so the loop and the plugin set share one dispatch and no second assembly arises here.
// - The one Before pass travels on the context into the admission ruling beside the call frame, so the pre-execution ruling consumes the risk grade its risk faces rendered and never runs a second risk face of its own.
// - The transformed final call is the one both executed and recorded; the identity it is admitted under stays the resolved CallID.
// - The receipt is the synchronous answer of the call: the model reads the minimal confirmation that the call happened, the task identities stay out of the request, and the settled result never answers the call again.
// - Every call of this decision is already admitted and answered with its receipt before the first wait for a settled result begins.
// - The settled result fact is the stored event the next decision of this range reduces; a call that recorded no fact contributes none.
// - The After pass reads only a fact whose canonical commit already happened: a failed observation is a visible gap in the returned presentation and never rolls the committed fact back, and a dropped presentation drops the presentation only. The presentation is the read-out the inspection face consumes; the loop keeps the committed fact itself.
// - The ruling of the response rules the calls before the first admission: a response the fuse holds is parked as one approval batch inside this dispatch, answered call by call when the batch does not run, and admitted whole in the order it was issued when the batch is approved. A call of a held response is never dispatched before the ruling that allows it, so the storm it belongs to leaves no task, no result fact and no degraded message behind.
// - The calls of an approved batch are read by one follow-up decision: each carries the flag its consumer reads to defer the decision that follows the dispatch until every call of the batch has settled, so the decision reads all their results as the batch the approver released.
// - The wait of a parked batch holds no model seat (the decision slot is vacated before this dispatch runs) and ends with the ruling, the expiry of the request or the cancellation of the invocation.
func (l *Loop) dispatch(ctx context.Context, inv Invocation, decision Decision, calls []model.ToolCall, tools map[string]trpctool.CallableTool, ruling callRuling) ([]model.Message, []admittedCall, error) {
	flow := decision.Binding.Flow
	var notice []model.Message
	whole := false
	if fuse := ruling.fuseOver(len(calls)); fuse != "" {
		batch := parkedBatchOf(inv.Address, decision, calls, ruling, fuse)
		outcome, by := l.awaitBatch(ctx, inv.Address, batch)
		consumerDebug("tagent: consumer tool fuse invocation=%s decision=%s fuse=%s calls=%d cap=%d ruling=%s approval=%s",
			inv.InvocationID, decision.DecisionID, fuse, len(calls), ruling.cap, outcome, batch.id)
		if outcome != batchApproved {
			return batchReceipts(calls, batchRefusalText(outcome, batch, len(calls), ruling, by)), nil, nil
		}
		whole = true
		notice = append(notice, batchApprovalNotice(len(calls), batch, by))
	}
	receipts := make([]model.Message, 0, len(calls)+len(notice))
	var running []admittedCall
	trigger := triggerSourceOf(inv)
	for _, call := range calls {
		payload := plugin.CallPayload{
			Address:       inv.Address,
			AgentID:       inv.Address.AgentID,
			CallID:        call.ID,
			ToolName:      call.Function.Name,
			Arguments:     append([]byte(nil), call.Function.Arguments...),
			TriggerSource: trigger,
			Meta: map[string]string{
				"invocation_id": string(inv.InvocationID),
				"decision_id":   string(decision.DecisionID),
			},
		}
		verdict := plugin.Allow()
		var hookErr error
		if flow != nil {
			payload, verdict, hookErr = flow.Call(ctx, payload)
		}
		if hookErr == nil && verdict.Kind == plugin.VerdictHold {
			payload, verdict = l.resolveHoldVerdict(ctx, inv.Address, call, payload, verdict)
		}
		if hookErr != nil || !verdict.IsAllow() {
			text := blockedCallText(verdict, hookErr)
			if err := l.commitBlockedCall(ctx, inv, decision, call, payload, verdict, hookErr, text); err != nil {
				return nil, nil, err
			}
			receipts = append(receipts, paired(call.ID, call.Function.Name, text))
			continue
		}
		if payload.Meta["governance.audit"] == "true" {
			if err := l.commitAuditCall(ctx, inv, decision, call, payload); err != nil {
				return nil, nil, err
			}
		}
		name := payload.ToolName
		if name == "" {
			name = call.Function.Name
		}
		native, ok := tools[name]
		if !ok {
			verdict := plugin.Deny("no tool named "+name, "unknown-tool")
			text := "tagent: no tool named " + name
			if err := l.commitBlockedCall(ctx, inv, decision, call, payload, verdict, nil, text); err != nil {
				return nil, nil, err
			}
			receipts = append(receipts, paired(call.ID, name, text))
			continue
		}
		frame := task.CallFrame{
			Identity: task.CallIdentity{
				InstanceID:   l.instance,
				InvocationID: inv.InvocationID,
				DecisionID:   decision.DecisionID,
				CallID:       call.ID,
			},
			Address:   inv.Address,
			Execution: executionSerialization,
		}
		callCtx := task.WithCallFrame(ctx, frame)
		if l.bindings != nil {
			if ledger := l.bindings.SkillLedger(); ledger != nil {
				callCtx = state.WithSkillLedger(callCtx, ledger, inv.Address)
			}
		}
		answer, callErr := native.Call(callCtx, payload.Arguments)
		switch out := answer.(type) {
		case task.AdmissionReceipt:
			if !out.Accepted {
				consumerDebug("tagent: consumer tool refused invocation=%s call=%s tool=%s by=admission", inv.InvocationID, call.ID, name)
				receipts = append(receipts, paired(call.ID, name, refusalText(callErr)))
				continue
			}
			consumerDebug("tagent: consumer tool admitted invocation=%s call=%s tool=%s task=%s", inv.InvocationID, call.ID, name, out.TaskID)
			if out.Kind == task.AdmissionFresh {
				if err := l.commitToolResult(ctx, inv, decision, call.ID, name, admissionText(out), callErr, verdictLevelOf(payload.Meta, verdict.Meta)); err != nil {
					return nil, nil, err
				}
			}
			receipts = append(receipts, paired(call.ID, name, admissionText(out)))
			running = append(running, admittedCall{callID: call.ID, tool: name, taskID: out.TaskID, batch: whole})
		case task.HoldReceipt:
			receipts = append(receipts, paired(call.ID, name, "tagent: the call is parked awaiting approval"))
		default:
			text := answerText(callErr, answer)
			if err := l.commitToolResult(ctx, inv, decision, call.ID, name, text, callErr, verdictLevelOf(payload.Meta, verdict.Meta)); err != nil {
				return nil, nil, err
			}
			if name == "skill_load" && callErr == nil {
				l.captureSkillLoadResult(inv.Address, payload.Arguments, answer)
			}
			receipts = append(receipts, paired(call.ID, name, text))
		}
	}
	receipts = append(receipts, notice...)
	return receipts, running, nil
}

// triggerSourceOf reports the first trigger-source stamp the ready events of
// one invocation carry.
func triggerSourceOf(inv Invocation) string {
	for _, evt := range inv.Ready {
		if stamp := evt.Meta[event.MetaKeyTriggerSource]; stamp != "" {
			return stamp
		}
	}
	return ""
}

// blockedCallText renders the paired refusal or hold text one blocked call
// answers the model with.
func blockedCallText(verdict plugin.Verdict, hookErr error) string {
	if verdict.Kind == plugin.VerdictHold {
		text := "tagent: the call is parked awaiting approval"
		if verdict.Reason != "" {
			text += ": " + verdict.Reason
		}
		if verdict.Ref != "" {
			text += " (approval " + verdict.Ref + ")"
		}
		return text
	}
	text := "tagent: the call was refused before execution"
	if hookErr != nil {
		return text + ": " + hookErr.Error()
	}
	if verdict.Reason != "" {
		text += ": " + verdict.Reason
	}
	if verdict.Rule != "" {
		text += " (" + verdict.Rule + ")"
	}
	return text
}

// commitBlockedCall lands the governance record of one call the kernel
// PreHook[Call] refused or held, before any refusal is handed back to the
// model. A commit failure is returned to the caller and aborts the dispatch.
func (l *Loop) commitBlockedCall(ctx context.Context, inv Invocation, decision Decision, call model.ToolCall, payload plugin.CallPayload, verdict plugin.Verdict, hookErr error, text string) error {
	kind := verdict.Kind
	if kind == "" {
		kind = plugin.VerdictDeny
	}
	subtype := "denial"
	if kind == plugin.VerdictHold {
		subtype = "approval"
	}
	toolName := payload.ToolName
	if toolName == "" {
		toolName = call.Function.Name
	}
	level := verdictLevelOf(payload.Meta, verdict.Meta)
	meta := map[string]string{
		event.MetaKeyEventSummary: text,
		"subtype":                 subtype,
		"tool":                    toolName,
		"rule_id":                 verdict.Rule,
		"reason":                  verdict.Reason,
		"governance.verdict":      string(kind),
		"governance.reason":       verdict.Reason,
		"governance.rule":         verdict.Rule,
		"governance.ref":          verdict.Ref,
		"governance.tool":         toolName,
		"governance.call_id":      call.ID,
	}
	if level != "" {
		meta["level"] = level
		meta["governance.level"] = level
	}
	if hookErr != nil {
		meta["governance.error"] = hookErr.Error()
	}
	key := event.EventID(fmt.Sprintf("governance-%s-%s-%s", inv.InvocationID, decision.DecisionID, call.ID))
	evt := event.Event{
		Key:       key,
		Type:      event.TypeGovernance,
		Timestamp: time.Now(),
		Message: model.Message{
			Role:     model.RoleTool,
			ToolID:   call.ID,
			ToolName: toolName,
			Content:  text,
		},
		Meta:         meta,
		Owner:        inv.Address,
		Source:       inv.Address,
		Target:       inv.Address,
		InvocationID: inv.InvocationID,
		InstanceID:   l.instance,
		DecisionID:   decision.DecisionID,
		CallID:       call.ID,
	}
	_, err := l.commitFactKey(ctx, inv.Address.AgentID, evt)
	return err
}

// commitAuditCall records one allowed call that requested governance auditing.
func (l *Loop) commitAuditCall(ctx context.Context, inv Invocation, decision Decision, call model.ToolCall, payload plugin.CallPayload) error {
	toolName := payload.ToolName
	if toolName == "" {
		toolName = call.Function.Name
	}
	level := verdictLevelOf(payload.Meta, nil)
	rule := payload.Meta["governance.rule"]
	reason := payload.Meta["governance.reason"]
	meta := map[string]string{
		event.MetaKeyEventSummary: "governance audit: " + toolName,
		"subtype":                 "audit",
		"tool":                    toolName,
		"rule_id":                 rule,
		"reason":                  reason,
		"governance.verdict":      string(plugin.VerdictAllow),
		"governance.tool":         toolName,
		"governance.rule":         rule,
		"governance.reason":       reason,
		"governance.call_id":      call.ID,
	}
	if level != "" {
		meta["level"] = level
		meta["governance.level"] = level
	}
	key := event.EventID(fmt.Sprintf("governance-audit-%s-%s-%s", inv.InvocationID, decision.DecisionID, call.ID))
	evt := event.Event{
		Key:          key,
		Type:         event.TypeGovernance,
		Timestamp:    time.Now(),
		Message:      model.Message{Role: model.RoleTool, ToolID: call.ID, ToolName: toolName, Content: meta[event.MetaKeyEventSummary]},
		Meta:         meta,
		Owner:        inv.Address,
		Source:       inv.Address,
		Target:       inv.Address,
		InvocationID: inv.InvocationID,
		InstanceID:   l.instance,
		DecisionID:   decision.DecisionID,
		CallID:       call.ID,
	}
	_, err := l.commitFactKey(ctx, inv.Address.AgentID, evt)
	return err
}

func (l *Loop) resolveHoldVerdict(ctx context.Context, addr event.Address, call model.ToolCall, payload plugin.CallPayload, verdict plugin.Verdict) (plugin.CallPayload, plugin.Verdict) {
	book := l.bookOf()
	if book == nil {
		reason := verdict.Reason
		if reason == "" {
			reason = "call held for approval without an approval book wired"
		}
		rule := verdict.Rule
		if rule == "" {
			rule = "approval.unwired"
		}
		return payload, withVerdictMeta(plugin.Deny(reason, rule), verdict.Meta)
	}
	name := payload.ToolName
	if name == "" {
		name = call.Function.Name
	}
	risk := verdictLevelOf(payload.Meta, verdict.Meta)
	req, err := book.ResolveHold(ctx, addr, name, payload.Arguments, risk, verdict.Rule, verdict.Reason, verdict.Ref)
	if err != nil {
		return payload, withVerdictMeta(plugin.Deny(err.Error(), "approval.error"), verdict.Meta)
	}
	if req == nil {
		return payload, withVerdictMeta(plugin.Deny("approval book returned no request", "approval.error"), verdict.Meta)
	}
	switch req.Status {
	case approval.ApprovalApproved:
		meta := make(map[string]string, len(payload.Meta)+1)
		for k, v := range payload.Meta {
			meta[k] = v
		}
		meta["approval.id"] = req.ID
		payload.Meta = meta
		return payload, plugin.Allow()
	case approval.ApprovalDenied:
		reason := req.Reason
		if reason == "" {
			reason = verdict.Reason
		}
		rule := req.RuleID
		if rule == "" {
			rule = verdict.Rule
		}
		return payload, withVerdictMeta(plugin.Deny(reason, rule), verdict.Meta)
	case approval.ApprovalExpired:
		return payload, withVerdictMeta(plugin.Deny("approval request expired", "approval.expired"), verdict.Meta)
	case approval.ApprovalPending:
		reason := verdict.Reason
		if reason == "" {
			reason = req.Reason
		}
		rule := verdict.Rule
		if rule == "" {
			rule = req.RuleID
		}
		return payload, withVerdictMeta(plugin.Hold(reason, rule, req.ID), verdict.Meta)
	default:
		return payload, withVerdictMeta(plugin.Deny("approval request carries no known status", "approval.error"), verdict.Meta)
	}
}

func verdictLevelOf(payloadMeta, verdictMeta map[string]string) string {
	if level := payloadMeta["governance.level"]; level != "" {
		return level
	}
	return verdictMeta["governance.level"]
}

func withVerdictMeta(verdict plugin.Verdict, meta map[string]string) plugin.Verdict {
	if len(meta) == 0 {
		return verdict
	}
	copied := make(map[string]string, len(meta))
	for k, v := range meta {
		copied[k] = v
	}
	verdict.Meta = copied
	return verdict
}

func (l *Loop) resolveRequestHold(ctx context.Context, inv Invocation, payload plugin.RequestPayload, verdict plugin.Verdict) plugin.Verdict {
	book := l.bookOf()
	if book == nil {
		reason := verdict.Reason
		if reason == "" {
			reason = "request held for approval without an approval book wired"
		}
		rule := verdict.Rule
		if rule == "" {
			rule = "approval.unwired"
		}
		return withVerdictMeta(plugin.Deny(reason, rule), verdict.Meta)
	}
	lastUser := ""
	for i := len(payload.Messages) - 1; i >= 0; i-- {
		if payload.Messages[i].Role == model.RoleUser {
			lastUser = payload.Messages[i].Content
			break
		}
	}
	rawReq, err := json.Marshal(struct {
		Model         string   `json:"model"`
		LastUser      string   `json:"last_user,omitempty"`
		DynamicSystem []string `json:"dynamic_system,omitempty"`
		Tools         []string `json:"tools,omitempty"`
	}{
		Model:         payload.Model,
		LastUser:      lastUser,
		DynamicSystem: payload.DynamicSystem,
		Tools:         payload.Tools,
	})
	if err != nil {
		return withVerdictMeta(plugin.Deny(err.Error(), "approval.error"), verdict.Meta)
	}
	req, resolveErr := book.ResolveHold(ctx, inv.Address, "model.request", rawReq, verdict.Meta["governance.level"], verdict.Rule, verdict.Reason, verdict.Ref)
	if resolveErr != nil {
		return withVerdictMeta(plugin.Deny(resolveErr.Error(), "approval.error"), verdict.Meta)
	}
	if req == nil {
		return withVerdictMeta(plugin.Deny("approval book returned no request", "approval.error"), verdict.Meta)
	}
	switch req.Status {
	case approval.ApprovalApproved:
		return plugin.Allow()
	case approval.ApprovalPending:
		reason := verdict.Reason
		if reason == "" {
			reason = req.Reason
		}
		rule := verdict.Rule
		if rule == "" {
			rule = req.RuleID
		}
		return withVerdictMeta(plugin.Hold(reason, rule, req.ID), verdict.Meta)
	case approval.ApprovalDenied:
		reason := req.Reason
		if reason == "" {
			reason = verdict.Reason
		}
		rule := req.RuleID
		if rule == "" {
			rule = verdict.Rule
		}
		return withVerdictMeta(plugin.Deny(reason, rule), verdict.Meta)
	case approval.ApprovalExpired:
		return withVerdictMeta(plugin.Deny("approval request expired", "approval.expired"), verdict.Meta)
	default:
		return withVerdictMeta(plugin.Deny("approval request carries no known status", "approval.error"), verdict.Meta)
	}
}

func (l *Loop) commitBlockedRequest(ctx context.Context, inv Invocation, decisionID event.DecisionID, verdict plugin.Verdict) error {
	kind := verdict.Kind
	if kind == "" {
		kind = plugin.VerdictDeny
	}
	subtype := "denial"
	if kind == plugin.VerdictHold {
		subtype = "approval"
	}
	level := verdictLevelOf(nil, verdict.Meta)
	meta := map[string]string{
		event.MetaKeyEventSummary: verdict.String(),
		"subtype":                 subtype,
		"tool":                    "model.request",
		"rule_id":                 verdict.Rule,
		"reason":                  verdict.Reason,
		"governance.verdict":      string(kind),
		"governance.reason":       verdict.Reason,
		"governance.rule":         verdict.Rule,
		"governance.ref":          verdict.Ref,
		"governance.tool":         "model.request",
	}
	if level != "" {
		meta["level"] = level
		meta["governance.level"] = level
	}
	evt := event.Event{
		Key:          event.EventID(fmt.Sprintf("governance-req-%s-%s", inv.InvocationID, decisionID)),
		Type:         event.TypeGovernance,
		Timestamp:    time.Now(),
		Message:      model.Message{Role: model.RoleUser, Content: verdict.String()},
		Meta:         meta,
		Owner:        inv.Address,
		Source:       inv.Address,
		Target:       inv.Address,
		InvocationID: inv.InvocationID,
		InstanceID:   l.instance,
		DecisionID:   decisionID,
	}
	_, err := l.commitFactKey(ctx, inv.Address.AgentID, evt)
	return err
}

func observeModelStream(ctx context.Context, stream <-chan *model.Response) (<-chan *model.Response, func() (int, string, model.Response)) {
	out := make(chan *model.Response)
	var mu sync.Mutex
	var count int
	var servedModel string
	var lastResp model.Response
	var hasResp bool
	reducer := model.NewReducer(nil)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(out)
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case resp, ok := <-stream:
				if !ok {
					return
				}
				if resp != nil {
					mu.Lock()
					count++
					if resp.Model != "" {
						servedModel = resp.Model
					}
					lastResp = *resp
					hasResp = true
					reducer.Observe(resp)
					mu.Unlock()
				}
				select {
				case out <- resp:
				case <-done:
					return
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	stop := func() (int, string, model.Response) {
		close(done)
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		if !hasResp {
			return count, servedModel, model.Response{}
		}
		if reduced := reducer.Outcome(); reduced.Body != nil {
			return count, servedModel, *reduced.Body
		}
		return count, servedModel, lastResp
	}
	return out, stop
}

// commitToolResult lands the result fact of one executed raw tool call through
// the kernel commit face. The fact carries the paired tool message byte for
// byte, so a replay and a PostHook read the same result.
func (l *Loop) commitToolResult(ctx context.Context, inv Invocation, decision Decision, callID, toolName, content string, callErr error, level string) error {
	key := event.EventID(fmt.Sprintf("tool-result-%s-%s", decision.DecisionID, callID))
	meta := map[string]string{
		event.MetaKeyEventSummary: content,
		"tool":                    toolName,
	}
	if level != "" {
		meta["governance.level"] = level
	}
	if callErr != nil {
		meta["tool_error"] = callErr.Error()
	}
	evt := event.Event{
		Key:       key,
		Type:      event.TypeActionCommand,
		Timestamp: time.Now(),
		Message: model.Message{
			Role:     model.RoleTool,
			ToolID:   callID,
			ToolName: toolName,
			Content:  content,
		},
		Meta:         meta,
		Owner:        inv.Address,
		Source:       inv.Address,
		Target:       inv.Address,
		InvocationID: inv.InvocationID,
		InstanceID:   l.instance,
		DecisionID:   decision.DecisionID,
		CallID:       callID,
	}
	_, err := l.commitFactKey(ctx, inv.Address.AgentID, evt)
	return err
}

// captureSkillLoadResult records the body one skill_load answer carried into
// the instance skill ledger when the tool itself wrote no ledger entry.
func (l *Loop) captureSkillLoadResult(addr event.Address, args []byte, answer any) {
	if l.bindings == nil {
		return
	}
	ledger := l.bindings.SkillLedger()
	if ledger == nil {
		return
	}
	var in struct {
		Skill string `json:"skill"`
	}
	if err := json.Unmarshal(args, &in); err != nil || in.Skill == "" {
		return
	}
	if _, exists := ledger.Get(addr, in.Skill); exists {
		return
	}
	body, version := skillBodyFromAnswer(answer)
	if body == "" {
		return
	}
	_ = ledger.Record(addr, state.LoadedSkill{Name: in.Skill, Body: body, Version: version})
}

// skillBodyFromAnswer extracts a skill body and version from a structured tool
// answer. A plain receipt string such as "loaded: <name>" carries no body.
func skillBodyFromAnswer(answer any) (string, string) {
	switch value := answer.(type) {
	case nil:
		return "", ""
	case map[string]any:
		body, _ := value["body"].(string)
		version, _ := value["version"].(string)
		return body, version
	case struct {
		Body    string
		Version string
	}:
		return value.Body, value.Version
	case string:
		var wire struct {
			Body    string `json:"body"`
			Version string `json:"version"`
		}
		if json.Unmarshal([]byte(value), &wire) == nil && wire.Body != "" {
			return wire.Body, wire.Version
		}
		return "", ""
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return "", ""
	}
	var wire struct {
		Body    string `json:"body"`
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &wire) == nil && wire.Body != "" {
		return wire.Body, wire.Version
	}
	return "", ""
}

// occupy takes the session decision slot for the named decision, waiting for
// the invocation already holding it to end its model decision instead of
// running a second one beside it.
func (l *Loop) occupy(ctx context.Context, inv Invocation, decisionID event.DecisionID) error {
	for {
		err := l.slots.Occupy(inv.Address, l.instance, inv.InvocationID, decisionID)
		if err == nil {
			return nil
		}
		if !errors.Is(err, state.ErrSlotHeld) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
}

// nextDecisionID mints the identity of one decision of the named range.
func (l *Loop) nextDecisionID(inv Invocation) event.DecisionID {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	return event.DecisionID(fmt.Sprintf("decision-%s-%d", inv.InvocationID, l.seq))
}

// intakeWindow bounds how many ended ranges keep their backflow bookkeeping in this
// loop: a range is minted per drive and per consumption segment, so a resident run
// mints one per segment, and the bookkeeping of the least recently ended range leaves
// the map once this many ended ranges stand in it. A range that has not ended is never
// recycled, so a drive in flight keeps the read set it accumulated.
const intakeWindow = 4096

// intakeFor returns the backflow intake of one invocation, creating it on first
// use.
//
// - A range that ended long enough ago mints an empty intake again: the address it ran
// at is not kept beside the recycled entry, so a notification landing after that many
// further ranges of the session commits no notice fact and is reported by its task
// account alone.
func (l *Loop) intakeFor(invocationID event.InvocationID) *intake {
	l.mu.Lock()
	defer l.mu.Unlock()
	in, ok := l.intakes[invocationID]
	if !ok {
		in = newIntake()
		l.intakes[invocationID] = in
	}
	return in
}

// retireIntake records that one range ended, so the window may recycle its
// bookkeeping: the settled cache, the waits and the read/observed sets of the range
// are read by nothing once the range ended, and a resident run mints a range per
// segment.
func (l *Loop) retireIntake(invocationID event.InvocationID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.retireIntakeLocked(invocationID)
}

// retireIntakeLocked appends one ended range to the recycle order and drops the
// least recently ended ranges past the window. The read is taken under the lock the
// creation of every intake takes, so a recycled entry is never one a drive reopens.
func (l *Loop) retireIntakeLocked(invocationID event.InvocationID) {
	l.ended = append(l.ended, invocationID)
	for len(l.ended) > intakeWindow {
		oldest := l.ended[0]
		l.ended = l.ended[1:]
		delete(l.intakes, oldest)
	}
}

// intake is one invocation's backflow intake: the address its range runs at,
// the cache of the settled tool messages that arrived before their wait began,
// the waits of the calls still running, the facts the range has already taken
// into its transcript and the facts it has already observed.
//
// The intake holds no notification lane of its own: a notification is a fact of
// the session chain, committed before it is admitted here, and a drive reads the
// notices of its range as a projection increment. The settled cache is the same
// shape for the delivery facts of the calls a decision admitted: a settled
// result is committed as the delivery fact of its range before it lands here,
// and the wait of its call pairs it through this cache. A notification of one
// invocation never reaches the intake of another.
// - The read set names the facts standing in this range's transcript: the notices it read and the input a decision boundary reported.
// - The observed set names the facts whose After pass this loop already ran, so neither set is exported and a boundary that meets the same fact again doubles nothing.
type intake struct {
	mu       sync.Mutex
	address  event.Address
	waiters  map[event.TaskID][]chan delivered
	settled  map[event.TaskID][]delivered
	read     map[event.EventID]bool
	observed map[event.EventID]bool
	// decisions, finalRound and trigger are the stable fields of the turn this
	// range closes on: the decisions it ran successfully, the reason its closing
	// round ran, and the trigger lineage its opening material carried. The output
	// fact commits them beside its input relation, so the chain states the closed
	// turn itself rather than a word derived after the fact landed.
	decisions  int
	finalRound FinalRoundReason
	trigger    string
}

// setAddress records the address the range of this intake runs at, so the
// delivery fact of a settled call names the range it lands in. Opening a range
// also starts the closing fields of its turn: a range identity a later
// consumption loop reuses begins a turn of its own instead of inheriting the
// count, closing round and trigger of the range that ended before it.
func (in *intake) setAddress(addr event.Address) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.address = addr
	in.decisions = 0
	in.finalRound = FinalRoundNone
	in.trigger = ""
}

// rangeAddress reports the address the range of this intake runs at, or the
// zero address while no drive of it recorded one.
func (in *intake) rangeAddress() event.Address {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.address
}

// delivered is one settled tool result as it arrives through the backflow: the
// native tool message it pairs and the stored fact identity that message was
// recorded under.
type delivered struct {
	msg  model.Message
	fact event.EventID
}

// newIntake returns an empty backflow intake.
func newIntake() *intake {
	return &intake{
		waiters:  map[event.TaskID][]chan delivered{},
		settled:  map[event.TaskID][]delivered{},
		read:     map[event.EventID]bool{},
		observed: map[event.EventID]bool{},
	}
}

// deliver hands one settled tool result to the wait of its task, or parks it
// until that wait begins.
func (in *intake) deliver(taskID event.TaskID, item delivered) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if waiters := in.waiters[taskID]; len(waiters) > 0 {
		waiters[0] <- item
		in.waiters[taskID] = waiters[1:]
		return
	}
	in.settled[taskID] = append(in.settled[taskID], item)
}

// terminalNotes collects pending single-ledger task reflows (including
// crash-recovery StatusInterrupted entries) and terminal notice facts recorded
// on the session's single causal fact chain for inv.
func (l *Loop) terminalNotes(ctx context.Context, inv Invocation) []model.Message {
	in := l.intakeFor(inv.InvocationID)
	prefix := NoticeFactPrefix(inv.InvocationID)
	var notes []model.Message
	for _, evt := range l.reflowPendingTasks(ctx, inv) {
		in.mu.Lock()
		if evt.Key != "" {
			if in.read[evt.Key] {
				in.mu.Unlock()
				continue
			}
			in.read[evt.Key] = true
		}
		in.mu.Unlock()
		notes = append(notes, evt.Message)
	}
	for _, evt := range l.sessionFacts(inv.Address) {
		if evt.Key == "" || !strings.HasPrefix(string(evt.Key), string(prefix)) {
			continue
		}
		if pipelineProgress(evt.Key, prefix) {
			continue
		}
		in.mu.Lock()
		if in.read[evt.Key] {
			in.mu.Unlock()
			continue
		}
		in.read[evt.Key] = true
		in.mu.Unlock()
		notes = append(notes, model.Message{Role: model.RoleUser, Content: evt.Message.Content})
	}
	return notes
}

// noticeFields decodes the canonical identity one notice fact was committed
// under: NoticeFactKey spells the range prefix beside the hex of the notice's
// own four-tuple (task:round:kind:seq), so the identity is recovered from the
// key rather than guessed from the material the notice reads as.
func noticeFields(key event.EventID, prefix event.EventID) ([]string, bool) {
	spelled := string(key)
	if !strings.HasPrefix(spelled, string(prefix)) {
		return nil, false
	}
	raw, err := hex.DecodeString(spelled[len(prefix):])
	if err != nil {
		return nil, false
	}
	fields := strings.SplitN(string(raw), ":", 4)
	if len(fields) < 3 {
		return nil, false
	}
	return fields, true
}

// noticeKindOf reports the category one notice fact was committed under, read
// from the canonical identity it carries rather than guessed from the material
// the notice reads as.
func noticeKindOf(key event.EventID, prefix event.EventID) task.NoticeKind {
	fields, ok := noticeFields(key, prefix)
	if !ok {
		return ""
	}
	return task.NoticeKind(fields[2])
}

// pipelineProgress reports whether one notice fact is a progress report of the
// task pipeline's own rounds: the category says so and the notice names the
// execution round it reports in.
//
// The round test is a category guard, not progress semantics: no producer emits
// pipeline progress, so the Round>0 branch is exercised by tests only, while a
// zero-round fact keeps the material. An execution-resource observation is not a
// producer here: host.observeExecState records an audit fact with no notice keys,
// so the progress category carries no execution state. A malformed round keeps
// the material. The zero-round shape is pinned in TestQuietProgressNotice's
// zero_round_progress_is_material case; change this criterion only beside it.
func pipelineProgress(key event.EventID, prefix event.EventID) bool {
	if noticeKindOf(key, prefix) != task.NoticeProgress {
		return false
	}
	fields, ok := noticeFields(key, prefix)
	if !ok {
		return false
	}
	round, err := strconv.ParseInt(fields[1], 10, 64)
	return err == nil && round > 0
}

// noticeText renders the input material one progress notification reads as: the
// task it reports and the round it reports in.
func noticeText(notice task.Notice) string {
	return fmt.Sprintf("tagent: task %s reports progress in round %d", notice.TaskID, notice.Round)
}

// progressNoteOf renders one progress notification as the input material its
// range reads: a user message naming the task and the round it reports in, with
// no tool identity, because the report of in-flight work answers no call.
func progressNoteOf(notice task.Notice) model.Message {
	return model.Message{Role: model.RoleUser, Content: noticeText(notice)}
}

// await waits for the settled tool result of one task and reports whether one
// arrived before the context ended. The wait pairs the result with the call the
// decision that admitted it is about to reduce: the settled result is committed
// as the delivery fact of the range before it lands in this cache, so the lane is
// the cache of that fact — kept for the synchronous pairing a decision needs, and
// never a second truth beside the chain.
func (in *intake) await(ctx context.Context, taskID event.TaskID) (delivered, bool) {
	in.mu.Lock()
	if pending := in.settled[taskID]; len(pending) > 0 {
		item := pending[0]
		in.settled[taskID] = pending[1:]
		in.mu.Unlock()
		return item, true
	}
	ch := make(chan delivered, 1)
	in.waiters[taskID] = append(in.waiters[taskID], ch)
	in.mu.Unlock()
	select {
	case item := <-ch:
		return item, true
	case <-ctx.Done():
		return delivered{}, false
	}
}

// aggregateReady turns the ready input of one invocation into the native
// messages of its next request, in the order the session admitted it: the
// native message of each event is kept as it stands, so a multi-tool assistant
// message and its per-call paired tool messages survive untouched. Only a
// message carrying no role of its own is filled from the frozen event type, and
// an event type the frozen table does not declare refuses the aggregation by
// name instead of rendering under a fallback role.
func aggregateReady(ready []event.Event) ([]model.Message, error) {
	msgs := make([]model.Message, 0, len(ready))
	for _, ev := range ready {
		msg := ev.Message
		if msg.Role == "" {
			role, err := RoleOf(ev.Type)
			if err != nil {
				return nil, err
			}
			msg.Role = role
		}
		msgs = append(msgs, msg)
	}
	return msgs, nil
}

// assistantOf projects the assistant message one reduced body carries, keeping
// the native tool calls of that message for the transcript that the next
// request replays.
func assistantOf(outcome model.Outcome) model.Message {
	if outcome.Body == nil || len(outcome.Body.Choices) == 0 {
		return model.Message{Role: model.RoleAssistant}
	}
	choice := outcome.Body.Choices[0]
	msg := choice.Message
	if len(msg.ToolCalls) == 0 {
		msg.ToolCalls = choice.Delta.ToolCalls
	}
	if msg.Role == "" {
		msg.Role = model.RoleAssistant
	}
	return msg
}

// callsOf reports the native tool calls one reduced body carries.
func callsOf(outcome model.Outcome) []model.ToolCall {
	if outcome.Body == nil || len(outcome.Body.Choices) == 0 {
		return nil
	}
	choice := outcome.Body.Choices[0]
	if len(choice.Message.ToolCalls) > 0 {
		return choice.Message.ToolCalls
	}
	return choice.Delta.ToolCalls
}

// failedStream synthesizes the failure polarity of a model entry error as a
// response stream, so the entry error reaches the same single reduction every
// stream does instead of standing a terminal judgement of its own.
func failedStream(cause error) <-chan *model.Response {
	ch := make(chan *model.Response, 1)
	ch <- &model.Response{
		Done:  true,
		Error: &model.ResponseError{Message: cause.Error(), Type: model.ErrorTypeStreamError},
	}
	close(ch)
	return ch
}

// paired builds the native tool message that answers one call: the output or
// the refusal text, kept byte-identical under the call identifier it pairs with.
func paired(callID, tool, content string) model.Message {
	return model.Message{Role: model.RoleTool, ToolID: callID, ToolName: tool, Content: content}
}

// episodeOfReady reports the application's own episode boundary the ready input
// of one invocation names, or an empty identity when none of its events names
// one: the episode of a record is read from the application boundary and never
// guessed from a session or a trace.
func episodeOfReady(ready []event.Event) event.EpisodeID {
	for _, ev := range ready {
		if ev.EpisodeID != "" {
			return ev.EpisodeID
		}
	}
	return ""
}

// answerText reports the answer text of a call kept in the shape the call
// returned it in: the tool output byte-identical beside a call that executed
// synchronously, or the named error of a call that never reached execution. The
// text carries no wrapper prefix of its own, so the content the model reads is
// the content the call produced.
func answerText(cause error, answer any) string {
	if cause != nil {
		return cause.Error()
	}
	switch out := answer.(type) {
	case nil:
		return ""
	case string:
		return out
	case task.AdmissionReceipt:
		return out.Text()
	default:
		return fmt.Sprintf("%v", out)
	}
}

// refusalText reports the native tool error of a call that was refused before
// execution: the named error kept as it stands beside a refusal that carries a
// reason of its own, or the plain refusal beside one that carries none.
func refusalText(cause error) string {
	if cause != nil {
		return cause.Error()
	}
	return "tagent: the call was refused before execution"
}

// admissionReceiptText is the whole content of one admission receipt: the
// minimal confirmation that the call happened. Nothing else of the admission
// travels to the model — not the task identity, not the running state, not the
// settlement promise. An admission is the system's own confirmation, and a
// system confirmation is never speaking material: the task id, the state word
// and the notification promise are exactly the fragments a model restates as
// an extra acknowledgement, so the confirmation is cut to this constant and
// the task keeps its own record of what it was admitted as.
const admissionReceiptText = task.AdmissionReceiptText

// admissionText reports the receipt text of one admitted call as that minimal
// confirmation. The answer still pairs with the call under the tool role and
// the call id, so the model can tell the call was admitted and that its result
// arrives later. The wording a model must act on stays outside this function:
// the approval hold keeps its "parked awaiting approval" and a refusal keeps
// its named reason.
func admissionText(receipt task.AdmissionReceipt) string {
	return receipt.Text()
}

// observationOf turns one settled result into the observation its call enters
// the next decision of the invocation with: the settled body kept
// byte-identical under the call identifier it belongs to, entered as input
// material of the range rather than as a second synchronous tool response under
// the same call identifier. This live observation renders as user input
// material deliberately — the settled body is fresh input of the range, not a
// replayed tool answer — while the replay path renders a settled fact under
// the tool role it originally answered a call with (see RoleOf).
func observationOf(msg model.Message, callID, tool string) model.Message {
	return model.Message{Role: model.RoleUser, ToolID: callID, ToolName: tool, Content: msg.Content}
}

// HistoryFace is the session transcript face the loop reads the accumulated
// history of a session from and writes one ended drive's transcript back to:
// the invocations of one session share the history the drives that already
// ended on it committed, while each drive aggregates only its own ready input
// beside that history and never batches with a neighbour. A session whose
// transcript a mapped sequence carries needs no second face here: that
// sequence is the one history of the session, so an implementation may answer
// none of its own beside it — and the facts of that chain are what the drive
// reads its range's input again from at every decision boundary. The face may
// also answer the presentation capability: an implementation whose
// chain already knows which facts the request prefix of its session presents
// reports them through SessionPresented(addr event.Address) map[event.EventID]bool,
// and the resident consumption loop reads that capability from this same face
// rather than from a second seam. A face that keeps no prefix answers no
// presentation, and the pull keeps the chain's own boundary. The redline list (4 rules):
//
// The redline list (4 rules):
// report the history the named session accumulated, as a copy the caller owns.
// report the facts of the named session in commit order, as a copy the caller owns.
// Does not batch the ready input of one invocation into another invocation's range.
// Does not rewrite or drop the history a committed drive left behind.
type HistoryFace interface {
	// SessionHistory reports the messages the named session accumulated across
	// the drives that already ended on it.
	SessionHistory(addr event.Address) []model.Message
	// CommitHistory appends the transcript one ended drive accumulated to the
	// history of the named session.
	CommitHistory(addr event.Address, msgs []model.Message)
	// SessionFacts reports the facts the named session committed, in commit
	// order: the chain a drive reads the input that landed in its own range
	// from at a decision boundary rather than at the start of the drive alone.
	// The signature is the one the run's own chain read carries, so the drive
	// reads the very ledger it commits through instead of a lane beside it.
	SessionFacts(addr event.Address) []event.Event
}

// SetHistory attaches the session transcript face this loop reads the shared
// session history from and commits one ended drive's transcript back to. The
// setter is separate from the constructor so the declared construction shape of
// the loop stays as it is. The face also carries the optional presentation
// capability: a chain that knows which facts its request prefix presents is
// read through this same attachment, so the loop has no second presentation
// seam to inject.
func (l *Loop) SetHistory(face HistoryFace) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.history = face
}

// sessionHistory reports the transcript the named session accumulated across
// the drives that already ended on it, as a copy the drive owns: a loop beside
// no history face shares no history and keeps every drive at its own input.
func (l *Loop) sessionHistory(addr event.Address) []model.Message {
	l.mu.Lock()
	face := l.history
	l.mu.Unlock()
	if face == nil {
		return nil
	}
	return append([]model.Message(nil), face.SessionHistory(addr)...)
}

// sessionFacts reports the facts the named session committed, as the chain read
// answers them: a loop beside no history face reads no chain and keeps every
// drive at the input it was handed.
func (l *Loop) sessionFacts(addr event.Address) []event.Event {
	l.mu.Lock()
	face := l.history
	l.mu.Unlock()
	if face == nil {
		return nil
	}
	return face.SessionFacts(addr)
}

// PresentedHistoryFace reports the session facts already presented in the request prefix.
type PresentedHistoryFace interface {
	SessionPresented(addr event.Address) map[event.EventID]bool
}

// sessionPresented reports the facts of the named session whose text the request
// prefix presents, and whether the attached chain face answered the presentation
// capability at all: a loop beside no face, or beside a chain that keeps no
// prefix, assembles no presentation and the caller keeps its own boundary. The
// read is derived from the chain attachment itself — the very ledger the pull
// already reads its facts from — so presentation is never a second seam that
// could disagree with the chain.
func (l *Loop) sessionPresented(addr event.Address) (map[event.EventID]bool, bool) {
	l.mu.Lock()
	face := l.history
	l.mu.Unlock()
	if face == nil {
		return nil, false
	}
	presented, ok := face.(PresentedHistoryFace)
	if !ok {
		return nil, false
	}
	return presented.SessionPresented(addr), true
}

// commitTranscript appends the transcript one ended drive accumulated to the
// history of its session, so the next invocation of the session reads the
// range's history as it actually ended. A loop beside no history face commits
// nothing.
func (l *Loop) commitTranscript(addr event.Address, msgs []model.Message) {
	l.mu.Lock()
	face := l.history
	l.mu.Unlock()
	if face == nil || len(msgs) == 0 {
		return
	}
	clean := stripSystemMessages(msgs)
	if len(clean) == 0 {
		return
	}
	face.CommitHistory(addr, clean)
}
