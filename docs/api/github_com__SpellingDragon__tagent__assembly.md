package assembly // import "github.com/SpellingDragon/tagent/assembly"

The checkpoint coordinator of one run: the framework's half of state management.
Consumers that hold recoverable state register a slice on the state seam; the
coordinator aggregates those slices at one partition-sequence cut and files the
aggregated state as one checkpoint fact. Recovery is the mirror of it — read the
newest checkpoint, hand every slice back to its holder, then replay the facts
that landed past the cut through seedFact's isolated rebuild (memory ledger
only, no After pass, no side effects) — so no consumer owns a recovery read path
of its own. The newest framework checkpoint comes from a backwards walk of the
commit order that stops at the first entry of the checkpoint type stating no
session, so the commits since that checkpoint bound the walk; anchor discovery
is one pass of the resident commit order that copies nothing and reads no body;
and the bodies read are the ones committed past each chain's cut, except a chain
the restored slices carry beside no fold product, which replays its whole chain.

The cut is consistent by construction, and the construction is an ordering of
the single-writer pipeline rather than a lock over it: the coordinator reads the
watermark, drains the pipeline to a quiet point, reads every slice there with no
lock of the run held, and files the checkpoint through one ordinary append.
  - The quiet point is a drain and not a fence: a commit holds the flight from
    its landing to the state it leaves its holder in, so a pipeline holding no
    flight has applied every fact it landed.
  - A settlement that lands past the cut is replayed again, and its settlement
    is idempotent, so the restored account is at worst caught up twice and never
    short.
  - Nothing is held across the holders' reads, so a holder that commits under
    its own lock never waits on the cut that is asking it for its state.

The owed-input state slice: the input rounds the chains of this run hold with
no answer, as the framework checkpoint carries them. The projection slice
states the material a restart presents, not the rounds nobody drove, so a cut
that covered an unanswered input would otherwise lose the drive it owes. The
slice states each owed round beside the address it belongs to and the instance
that accepted it, and a boot reads it as the rounds committed before the cut
so an answer that landed past the cut still settles the round it answers.
The rounds are also the material's required facts: a restore reads each one back
by identity, and a chain that states no entry for one refuses the restore by
name instead of losing the drive.

The same file states what one chain's retention keeps (see SessionRetention):
the read dependencies every holder states beside its material are the events the
chain still needs, so the active log of a chain is bounded by what its consumers
read back and never by how recently a fact landed.

The compression consumer's state slice: the judgments a chain filed that no
product answers yet. The cut states that batch beside the projections it serves,
so a boot executes every judgment the covered facts filed without reading one of
those facts back, and a judgment a product answers states nothing: its request,
its answer and the folding it caused stay on the chain, which is what bounds the
slice by the batch still owed instead of by the judgments the chain ever filed.

The compression consumer: the execution half of compression. A producer judges
material over its bound and files a compress request; the consumer reads the
material that request names, folds it through the projection and files the
compress product the execution minted. Judgment and execution share no step,
so what material went is a fact of the chain beside why it went.

The compression consumer's own mount: the one place its concrete type
is constructed. The consumer executes the judgments the age fold files,
so its mount also installs it as that plugin's executor; the age fold finds it
constructed whichever order the catalog lists the two in.

The mount is also where the account declares the read a restored cut leaves it:
the slice states its own coverage, so the boot reads the compression facts a
cut carrying no such slice leaves unstated without the coordinator naming a
consumer.

The governance state of a host as the framework checkpoint carries it:
the ledger and the goal registry that fold the two governance streams and
the approval book the rulings park calls with. The host seats that state on
the run's state seam, so one cut states it and one restore puts it back — a
restarted process reads a state the size of the governance state it holds
instead of the stream and the request files it committed.

The seat and the streams are one recovery: the cut states where each stream
ended and the index it folded, and the events past the cut are the tail the bind
folds beside it. A process whose checkpoint states no governance cut restores
the zero cut, so the tail past it is the whole stream and the approval book
reads the request files — the same state a young run starts from.

Boot is the turnkey entry of the composition root: it reads one host document,
resolves the declaration it carries, and returns the Host the application
drives. The Host owns the assembled run, the scheduled reflection and the
two loopback endpoints; the application fills the outbound message face,
the approval face and the reflection delivery face through the options,
and reads nothing else out of the document.

The trajectory capture of a booted host: one account per assembled run.
Boot opens the file writer under the storage tier's trajectory directory and one
bounded sink over it, and the run fixes, admits and seals every turn through the
scope below.

The capture is one account however many turns it spans, while the execution
loop seals the capture it holds at the end of every drive. The scope therefore
keeps the loop's per-turn seal from closing the run-wide sink: a turn ends
without ending the account, and Close seals the real capture once, after the run
drained.

The delivery account of the host: the assistant bodies one drive generates
become delivery obligations on the fact chain itself before any body leaves,
and a restart resumes every obligation the chain still names.

- owed 声明嵌在 agent_output 的 Meta 里，随答案同一笔提交：链上不会出现“答案已落链而义务未立”的形态。 - 结算事实族
delivery.settlement 追加式落链：键 = delivery.<交付身份>.<终态>，终态 ∈ {held.<reason>, sent,
refused, headless-retired} ∪ 迁移专用 owed；同（身份,终态）键重放不添第二条，同键异内容按既有事实键冲突拒收；held
的 reason ∈ {approval, retrying, retry-exhausted, unknown}。 - DeliveryConsumer
是消费挂点：读链驱动的、自持计时的重试状态机（1s/4s/16s，上限 3 次；明确失败才自动重试，纯超时/不可辨归未知不重发）。 - 恢复只读链：补送范围 =
无结算事实 ∪ held(retrying)，已确认 sent 不重发（at-least-once：发过未销账的窗口内可能重发一次，收方按交付身份去重）。 -
旁路 KV 记录保留迁移读：迁移把记录转成事实并保留只读审计；事件化是唯一路径，没有回退账本，也没有开关。

The delivery state slice: the host's whole deliverable account as the framework
checkpoint carries it. The account is the obligations still owed with the body,
target, lineage, hold moment and retry attempt they stand under and the hold
ordering sequence. A slice of this size is the size of the work in flight,
never the size of the history the process committed — that is the whole point of
the checkpoint: a restarted host restores an account that does not grow with the
chains it already settled.
  - The settled set is stated by the cut instead of by a token per obligation:
    a settlement fact whose landing sits at or before the checkpoint's offset
    is covered, so every obligation outside the owed list that landed before
    the cut is settled by construction. A state token per settled identity would
    make the checkpoint grow with the history it exists to bound, and the chain
    behind it still answers any one obligation by its exact key.
  - The settlement fact of every owed obligation travels as the slice's required
    fact, derived from the identity and state the payload states: the retention
    of the chain keeps the events its consumers declare they read back, so the
    account states the dependency instead of leaving it to a registry beside the
    state.

The diagnostic visibility face of the host: the unified runtime reading beside
the reflection, training and observation faces, each opened by the switch the
host was started with. Every section reads the owner that already holds the fact
— the query projection, the publication entry, the reflection anchor store,
the recording loss account and the presentation sink — and keeps no second copy
of the live scene.

A face whose switch is off, or whose subsystem the assembly carries no wiring
for, names that state in its reason instead of answering a zero reading that
would pass for an idle subsystem.

The host document dialect one Boot call decodes and the assembly it spells:
the declared agents, their prompts, tools and providers, and the model each
agent samples through. The document is the host's own reading of the shared
declaration shape, so a section the core shares is read here exactly as the
declaration reads it, and only the application section stays opaque.

The loopback endpoints of the host: the liveness probe a supervisor polls, the
task endpoint an inbound channel posts to, and the reload endpoint a supervisor
posts to after it rewrites the configuration source. Every endpoint but the
counter face authorizes through the one gate before it answers, and a face that
is switched off names that state in its reason instead of answering a request it
never accepted.

The model sampling of one declared agent: the temperature, thinking switch,
reasoning effort and output limit a host document declares flow onto every
request of that agent's model. The wrapper sits between the published binding
and the model the provider registry built, so a parameter declared in the
document reaches the provider even though the trpc model constructors accept no
per-model sampling of their own.

The wrapper fills a value only while the request itself names none:
an undeclared parameter is never written as a zero, and a sampling a request
already carries is never overridden.

The configuration reload of a booted host: the document is read again,
the declaration it carries is published through the one publication entry, and
every agent whose lease holds a version other than the one the document names
has the move judged as one configuration change of the model dimension on its
own pipeline. The lease mounted on the agent runs the rebuild, publication and
installation order, so a reload never installs a model outside the event-driven
configuration path the run already owns.

The document is the host's own dialect, so a reload reads it with the same
strict decoder Boot reads it with; a document the decoder refuses changes
nothing at all.

The host-owned tools and ports: the send tool the model calls across tasks and
sessions, the scheduled reflection plan and the port that commits its body to a
session, and the request shape an inbound channel posts to the task endpoint.
Each one is a face the host contributes to the assembly, so the host builds it
here rather than leaving the wiring to every deployment.

The builtin plugin catalog: one entry per feature the framework mounts out of
the box, beside the resolution the default boot flow, the host assembly and a
plugins: declaration drive. The assembly root names no feature: it forwards
the collections this file resolves, so adding a plugin is a catalog line plus,
for an agent plugin, a declaration line.

This file and assembly/compress_mount.go are the plugin registry
implementation registered under mounting.registry_implementation in
golden/runtime/architecture.json. That is why the R5a mount rule does not judge
the concrete constructions they carry: they are the one legal place a plugin is
built, and judging them would make the rule unsatisfiable.

The binding-window observer (stable plugin name replay-window): a binding
configuration change is the one committed fact that states a declaration moved,
so the fold window of the session chains this run already holds is read again
from the declaration the publication put in service instead of waiting for the
next attach of that chain.

The minimal public assembly entry of the runtime: one Run assembles the shared
faces once, publishes the candidate bindings of one declaration through the
sole publication entry, and drives the agent's own persistent event loop per
invocation. This entry is the only public door the execution domain opens;
a later host assembly builds on it instead of assembling a second runtime beside
it.

The assembly is real, not a test stand-in: the model, tools and binding
generation come from prepare and the state owner exactly as a production
assembly would, the tool calls are admitted through the task registration
wrapper, and the terminal of every decision is reduced by the model package's
single reduction entry.

SettleDriver is the event-driven face of one unattended settle: it observes the
delivery facts this run commits for a terminal task notification and drives one
follow-up turn at the address the notification froze its routing to.

The trigger surface is closed, and the anti-loop is semantic rather than a
blacklist:

  - Only the terminal kinds settled, failed and cancelled fire; accepted and
    progress do not.
  - A backflow settle commits the very delivery fact the delivery face commits,
    so the trigger table reads it as one fact family; what keeps the fired
    turn from firing itself is the account, not the fact: the entry such a
    commit settles is claimed or consumed by the process that drove the call,
    and the pump drives only entries still pending.
  - The fired turn commits no settle fact with a lineage, so it can never fire
    itself again.
  - The mailbox is the one account that answers whether work waits:
    a notification waits there until a turn claims it, drives it and consumes it
    on that same account, so one notification starts one turn however often it
    is observed.
  - The attempt record is the second fence a restart reads: a turn that already
    landed its terminal is closed with its consumption receipt instead of driven
    again, so a stop between the terminal fact and the receipt replays no second
    turn.
  - A delivery fact the chain does not hold is supplied by the pump from the
    owed seat through the family's own renderer, so a refused write costs
    the notification a turn it drives instead of an obligation no reader ever
    closes.

The semantic summary of one oldest band: the model face behind the history
summary a fold files. The mechanical reads of the band are handed to the model
of the session's agent, and the answer becomes the summary fact's text, so what
the model reads for the oldest material is a gist of it rather than one line
per consumed entry. The answer carries no byte bound of its own: the sampling
the agent declared bounds the model's output, and the projection truncates the
mapped line it presents. A session whose agent holds no model answers no gist at
all: the consumer keeps the mechanical form instead of inventing one.

Package assembly is the composition root of the runtime: the single point
where a pure organization declaration becomes a live runtime, and the only
dependency-injection site of the process. Assemble is the sole assembly entry
and the Run it returns is the face the host drives; no second assembly entry
sits beside it. The package was the module-root package tagent until D16 moved
it whole into assembly/.

The root establishes the shared faces before any candidate binding is prepared
and assembles the execution face on top of them, and it keeps no second
copy of the live scene: the effective bindings belong to the state owner,
the obligations it admits belong to the task layer, and the readings it serves
are derived from the facts those owners already hold. The one piece of the
scene the run holds in its own right is the session transcript, which is the
execution scene's read-out face and not a copy of anything an owner holds;
the serializable scene is its facts beside its configuration, never a snapshot
of the conversation body, so a later process recovers the body by replaying the
durable fact chain instead of restoring a body snapshot kept beside the facts.

The task state slice: the account of the task registry as the framework
checkpoint carries it. Every other slice states work the process holds in
flight; this one states the tasks the registry is still driving, so a restarted
run knows its open work before it reads a single chain. A task the run finished
states nothing here, and the chain stays the truth of it: the slice spares the
covered part of every open chain and nothing else, which is what keeps its body
equal however many tasks the storage already settled.

The slice is also the owner of the restore prerequisite that account carries: it
seats the durable account from the payload it states before any holder restores
the state that reads it (see SeatRestore), so the boot that restores the mailbox
reads a seated account without the coordinator reading what this slice states.

The bounded read the rest criterion owes one session chain: the rounds the chain
holds past its newest answer, read from the chain's own range instead of from
the window the cut bounded.

CONSTANTS

const (
	// DeliveryReceiptDenied is the receipt of an attempt that reached no target.
	DeliveryReceiptDenied = "denied"
	// DeliveryReceiptBroken is the receipt of an attempt whose round could not be withdrawn.
	DeliveryReceiptBroken = "broken"
)
    DeliveryReceiptDenied and DeliveryReceiptBroken are the two receipts an
    attempt that reached nothing stands at: denied for a delivery the face
    turned away — a gate, a task table or a round that never landed the body
    — and broken for one whose round nothing served could not be put back,
    so the account of the attempt is the only place that failure survives.

    Both are receipts of an account, never result text: the model reads the
    two-state dialect of the send face, and the record is what makes the refusal
    queryable afterwards rather than living only in the sentence the caller was
    answered with.

const AgeFoldPluginName = "age-fold"
    AgeFoldPluginName is the stable name the age fold plugin instance answers.

const CompressionConsumerName = "compress-consumer"
    CompressionConsumerName is the stable name the compression consumer answers.

const DeliveryReceiptSent = "sent"
    DeliveryReceiptSent is the one receipt a body that reached its target stands
    at: the body landed in the chain of the destination it named. It is the
    frozen word of the delivery receipt entry, so both delivery families read
    the same receipt for a body that landed and a receipt no fact states reads
    as this one.

const DiagnosticSwitchEnv = "TAGENT_DIAGNOSTICS"
    DiagnosticSwitchEnv names the environment variable the host reads the
    diagnostic switches from: a comma-separated list of subsystem names.

VARIABLES

var (
	// ErrModelLeaseMissing reports a model lease option that names no lease: a
	// version in effect is never invented by the assembly.
	ErrModelLeaseMissing = errors.New("tagent: the model lease option names no lease")
	// ErrModelLeaseUndeclared reports a model lease attached to an agent the
	// declaration does not declare: the declaration is the authorization, so a
	// lease beside no declared agent is refused rather than mounted unwired.
	ErrModelLeaseUndeclared = errors.New("tagent: the model lease names an agent the declaration does not declare")
	// ErrModelChangeOwnerMissing reports a model change naming an agent this
	// run holds no lease for: no lease means no version to move, and the change
	// is refused by name rather than committed against nobody.
	ErrModelChangeOwnerMissing = errors.New("tagent: the model change names an agent this run holds no model lease for")
	// ErrModelChangeTargetMissing reports a model change that names no target
	// version: an unidentified version is never installed.
	ErrModelChangeTargetMissing = errors.New("tagent: the model change names no target version")
	// ErrModelChangeUncommitted reports a model change whose fact did not commit:
	// the judgment reached no ledger, so no observation can read it back.
	ErrModelChangeUncommitted = errors.New("tagent: the model change fact did not commit")
	// ErrCaptureUnscoped reports a capture this assembly cannot scope to one
	// request view: the loop hands a decision's view material per request, and a
	// capture beside no scope would have to invent the view it fixes.
	ErrCaptureUnscoped = errors.New("tagent: the capture cannot be scoped to one request view")
)
    ErrModelLeaseMissing and the lease wiring errors beside it name the way the
    model lease wiring was refused, so a host routes each by name instead of
    matching on message text.

var ErrCheckpointRequiredFactUnstated = errors.New("assembly: the checkpoint names a required fact the chain no longer holds")
    ErrCheckpointRequiredFactUnstated reports a checkpoint naming a committed
    fact its restore reads back that the chain states no entry for. The slice
    states the identity of every fact it still reads, so a chain that answers
    none for it is a checkpoint no boot can complete: the consumer would start
    beside state it never restored, and the work the fact carries would be
    silently lost instead of the restore refused by name.

var ErrCheckpointSurvivorUnstated = errors.New("assembly: the checkpoint names a survivor the chain states no entry for")
    ErrCheckpointSurvivorUnstated reports a checkpoint naming a survivor the
    chain states no entry for. The checkpoint names every survivor by identity,
    type, summary and moment and leaves the text to the chain, so a key the
    chain does not state is a checkpoint no boot can rebuild: restoring the
    entry beside no text would present the model material the process never
    wrote.

var ErrCheckpointUnreadable = errors.New("assembly: the checkpoint fact states no readable checkpoint")
    ErrCheckpointUnreadable reports a checkpoint fact whose payload does not
    state the cut and slices its identity was content-addressed over, so no
    state is restored from it.

var ErrCommittedFactMissing = errors.New("tagent: the committed fact is not held by this run")
    ErrCommittedFactMissing reports a fact identity this run holds neither in
    its live ledger nor in the storage tier it was assembled over.

var ErrDeliveryNotFound = errors.New("tagent: no held delivery names that identity")
    ErrDeliveryNotFound reports an approval or refusal that names no held
    delivery: no hold was issued under that identity, or a decision already
    consumed it. A repeated decision is refused by name and delivers nothing.

var ErrDiagnosticSwitchUnknown = errors.New("tagent: the diagnostic switch names no subsystem of this host")
    ErrDiagnosticSwitchUnknown reports a diagnostic switch naming no subsystem
    of this host: the switch is refused by name instead of being dropped in
    silence, so a misspelt face never reads as a closed one.

var ErrGovernanceMissing = errors.New("tagent: the formal assembly carries no governance")
    ErrGovernanceMissing reports a formal assembly that carries no governance:
    the sole publication entry is driven under a real governance and never under
    a stand-in that passes every required check by construction.

var ErrHostAddressMissing = errors.New("tagent: the invocation names no complete session address")
    ErrHostAddressMissing reports an invocation that names no complete session
    address: the runtime is driven at an explicit address and never at a
    most-recent one.

var ErrHostAgentUndeclared = errors.New("tagent: the invocation names an agent the published organization does not declare")
    ErrHostAgentUndeclared reports an invocation whose address names an agent
    the declaration in effect does not declare: a generation that removed an
    agent answers new input at that address by name, while every fact the agent
    already committed stays on the chain and no cancellation is invented for it.
    The address of an agent the generation still declares is never refused here,
    even when it stopped being the entry.

var ErrHostClosed = errors.New("tagent: the host is closed")
    ErrHostClosed reports an invocation or endpoint drive that reached a host
    whose close already began.

var ErrHostConfigMissing = errors.New("tagent: the host names no configuration path")
    ErrHostConfigMissing reports a Boot call that names no configuration path:
    the host has no document to read, so no runtime is assembled.

var ErrHostEmptyTask = errors.New("tagent: the task request carries no user message")
    ErrHostEmptyTask reports a task request whose messages carry no user
    content: a turn reads user input only, so the request is refused by name.

var ErrHostMeditationToolMisplaced = meditation.ErrToolMisplaced
    ErrHostMeditationToolMisplaced reports a document whose reflection would
    deliver through a face it does not carry: an independent curation agent that
    enables meditation with a declared deliver_to white list but declares no
    send tool could never write its delivery, so the boot refuses it by name.
    Host self-reflection is not judged here: its dedicated reflection session is
    granted send by the meditation plugin (session-scoped), while the entry tool
    face deliberately carries none.

    The refusal is the plugin's own: the mount judges the declaration it depends
    on, and the host exports that verdict beside its other boot refusals so a
    caller reads one error identity whichever layer answers.

var ErrHostNoActiveSession = errors.New("tagent: no user session has been admitted yet")
    ErrHostNoActiveSession reports a task request arriving before any user turn:
    the endpoint carries no session identity of its own, so it drives the one
    session the host admitted last.

var ErrHostReloadRestartRequired error = errHostReloadRestartRequired{}
    ErrHostReloadRestartRequired reports a reload that moves a field whose
    only consumer the process itself built: the storage tier and its root,
    which every chain of the run is opened over. No generation rebuilds
    those consumers, so the reload refuses the change by name rather than
    answering success for a value nothing reads; a host that needs it is
    restarted with the document. Every other section a document declares is
    rebuilt by a generation-scoped consumer and moves with the generation
    (restartRequiredChanges names the fields that stay).

var ErrHostReloadStructural = errors.New("tagent: the reload cannot apply its change without a restart")
    ErrHostReloadStructural is the family of reload refusals the running host
    cannot take into service. The entry agent and the declared agent set are
    no longer refused by it: a reload publishes them as one generation, builds
    the native pieces of an added agent and judges the next turn and delivery
    against the generation in effect. What stays in the family is the change
    whose only consumer Boot built — the restart-required fields — so every face
    that maps the family answers the refusal the same way.

var ErrHostSenderMissing = errors.New("tagent: the host carries no outbound message sender")
    ErrHostSenderMissing reports a host that admits an invocation or a drive at
    the user address beside no outbound message sender: the turn would produce
    output nothing can deliver, so the run is refused by name. A document that
    grants the send tool demands no sender, because a send reaches no channel.

var ErrHostUnauthenticated = errors.New("tagent: the task request is not authenticated")
    ErrHostUnauthenticated reports a task request whose subject did not
    authenticate: a configured credential must arrive as a bearer token,
    and a face beside no credential admits the loopback peer only.

var ErrMemoryDeclaration = errors.New("tagent: the memory declaration is inconsistent")
    ErrMemoryDeclaration reports a memory declaration that cannot be merged into
    one storage tier and one semantic engine: a declaration that names half a
    storage tier, two agents that name different tiers or engines, an engine
    beside no tier at all, or a declaring agent that names no positive context
    window.

var ErrMemoryEngine = errors.New("tagent: the memory engine declaration is invalid")
    ErrMemoryEngine reports a semantic engine declaration the core cannot
    assemble: an unknown backend, a negative retrieval bound, or an embedding
    connection that does not name what its provider needs.

var ErrNoSummaryModel = errors.New("assembly: the session names no model for a band summary")
    ErrNoSummaryModel reports a band summary asked of a session whose agent
    holds no model: the consumer reads it as the degradation the mechanical form
    stands for, never as a failed fold.

var ErrNoticeTurnIncomplete = errors.New("tagent: the follow-up turn did not complete its delivery")
    ErrNoticeTurnIncomplete reports a follow-up turn that ended without the
    completed delivery its notification owed: a stopped or failed turn hands
    its mailbox entry back unconsumed, so the work stays owed and the next wake
    drives it again, while only a turn that really delivered closes the entry
    beside its consumption receipt.

var ErrObservationUnwired = errors.New("tagent: the run is assembled beside no observable storage tier")
    ErrObservationUnwired reports an observation read attempted on a run
    assembled beside no storage tier: the face is refused by name rather than
    answered as an empty chain.

var ErrRetrievalUnwired = errors.New("tagent: the run carries no retrieval face (assembled beside no storage)")
    ErrRetrievalUnwired reports a recall against a run assembled beside no
    storage tier: the retrieval face reads the durable chain on demand, and a
    run whose facts live only in memory carries no such store, so the recall is
    refused by name instead of answered as an empty reference set that would
    read as "nothing was found".

var ErrSettleDriverUnwired = errors.New("tagent: the settle driver is not wired")
    ErrSettleDriverUnwired reports an observation on a driver whose fact lookup,
    mailbox account or follow-up face was never wired: a gap by name instead of
    a silent no-op that reads as a delivered turn.

var ErrUnknownAgentReference = errors.New("tagent: the agent reference names no declared agent")
    ErrUnknownAgentReference reports an agent reference that names no declared
    agent.

var ErrUnknownHostTool = errors.New("tagent: the declared tool is not contributed by this host")
    ErrUnknownHostTool reports a declared tool this host does not contribute.

FUNCTIONS

func Assemble(ctx context.Context, decl *config.Declaration, agents map[event.AgentID]NativeAgent, opts ...Option) (*Run, error)
    Assemble builds the minimal public assembly of the runtime and publishes the
    first binding generation of the declaration before it returns: the shared
    faces are established in order, the tools of every agent are registered
    through the task wrapper, and the candidate passes the sole publication
    entry under the governance the assembly is configured with. A formal
    assembly carries no stand-in governance and is refused by name beside none.
    With a storage tier configured, the task facts persist through that tier
    and the chains it already holds are folded back into the registry before the
    assembly returns. A construction or publication failure frees only what that
    candidate acquired and returns the failure as the cause.

    The loop borrows through the sole publication entry, so every borrow carries
    the retirement drain of the generation it took. The redline list (4 rules):
    MUST establish the shared faces in order and publish the first binding
    generation before it returns. MUST free only what the failed candidate
    acquired. MUST NOT carry a stand-in governance in a formal assembly.
    MUST NOT return a half-assembled run beside a publication failure.

    - The producer of the closing round reads the budget its own agent
    declares over the same declaration the loop's table was set from,
    so the judgment the chain carries names the policy the drive runs under.
    - The consumer of compression judgments is an instance of the material flow
    like the fold that judges them, so every agent's After pass executes the
    judgments already filed instead of waiting for a producer to hand them over.
    - The producer of the closing round is an instance of the same flow: every
    agent's After pass judges the budget of the segment its commit grew, so
    the closing round of a spent budget stands on the chain as the fact it is.
    - The loop builds the writer ledger for itself and the run reads it through
    the loop, so the close judges the very registrations the productions made.
    - The run-level plugin factories run in the order their options were applied
    and each exactly once, and a factory that fails stops the sequence with its
    position named and mounts nothing any factory answered. - The recoverable
    state a caller contributes mounts on the run's state seam ahead of the boot
    restore, so the cut restores into the holder the caller declared instead of
    waiting for a mount that comes after it.

func Boot(configPath string, opts ...HostOption) (*Host, error)
    Boot reads one host document and returns the assembled host: the declaration
    is resolved from the document, the models, tool instances, storage tier,
    embedder and reflection plan are built for it, the run is assembled through
    Assemble, and the reflection driver and the loopback endpoints start beside
    it. Every failure before the assembly returns the named refusal and leaves
    nothing running.

    - The meditation pass yields to the model requests of the observed session,
    and the read of them is the consumption loop's own: the driver is assembled
    before the loop is, so the face is a method value that reads it when a pass
    runs.

    - Every decision of a segment runs under the lineage of the material that
    opened it, so a body a call of that decision sends leaves under the line of
    its own turn instead of the send tool's own default; the direct drive stamps
    the same line on its context.

    - The one approval book of a boot is the host-attached book when the
    caller mounted it, and a boot-local book under <root>/approvals only fills
    a process that declared none, so a caller that mounted the default book
    keeps ruling the very book it handed over; the risk-rule gate, the loop's
    batch fuse and the assembly's attention reading read that same book,
    so the presence a reader sees and the seat a held call is parked through are
    one book and never two.

    - A fuse declaration on the entry agent wires the loop: a response above the
    call cap parks its whole batch on that one book before anything executes,
    and a declaration that names no cap leaves the limit the process already
    declared in place.

    - TAGENT_GCTRACE=1 asks for the runtime's GC trace, which the runtime
    reads when the process starts: a boot merges GODEBUG=gctrace=1 so the
    subprocesses this host starts trace, and names in one line that the host
    process itself traces only when it was launched beside it. - nativeFor is
    the one construction of an added agent's shared model: Boot builds the
    first generation through it, and a reload builds an agent its document adds
    through it over the ports bound in this call. The tools of that agent are
    not part of it, because they belong to the face its generation rebuilds.
    - The generation-scoped consumers mount unconditionally: the execution
    consumer and the host's own native face consumer are wired by this call,
    so a declaration that grants neither still builds over them and a reload
    that adds an agent carrying either takes effect without a restart.
    The execution consumer resolves the tmux capability on the first call of its
    face, so a host that never runs an execution pays nothing for the mount.
    - The reflection instance is mounted unconditionally and forwards every
    commit to the driver of the generation in effect, so a reload that moves or
    adds a meditation section replaces the driver behind an instance this run
    already holds. - The host's own native face consumer mounts last, after the
    meditation consumer whose reflection plan the tool, skill and file face it
    composes builds over: the order these options are applied in is the order
    the registry builds. - The reflection anchor store is wired whether or not
    the boot document enables meditation: each generation mounts its loop over
    the store of the record its own plan names, so a generation that enables,
    moves or drops meditation reads the anchor record it declares and a rebuilt
    loop continues from the watermark the previous one consumed. - The caller's
    own contributions reach this assembly: every builder attached through
    WithPlugins and every consumer mounted through WithGenerationConsumer
    is replayed ahead of the ones this entry mounts itself, so a contributed
    factory runs once in the caller's declared order and a caller's consumer
    registers before the host's own. - Every state slice the caller mounts
    through WithStateSlice is replayed into the same assembly, so it mounts
    on the run's state seam before the boot restore and the cut restores into
    the caller's holder; a slice the checkpoint states beside no holder is
    still refused by name. - A face this entry builds itself — the capture, the
    embedder, the memory plan, the model leases, the observation and recording
    faces, the execution ledger, the generation faces and ports, the reflection
    anchors, the task terminal TTL and the boot reconciliation — is refused by
    name when a caller declares one through an option, because the value would
    be dropped without effect; Assemble is the entry that seats a caller's face.
    The contributions listed above are replayed as before.

func DiagnosticSwitchesFromEnv() (DiagnosticSwitches, error)
    DiagnosticSwitchesFromEnv reads the diagnostic switches the host process
    was started with. The variable carries a comma-separated list of subsystem
    names; an empty variable opens no optional face, and a name outside the
    three subsystems is refused with ErrDiagnosticSwitchUnknown.

func EnvironmentBlockGenerations() int64
    EnvironmentBlockGenerations reports how many environment blocks the request
    boundary has rendered in this process so far.

func MemoryPlanOf(decl *config.Declaration, storageType, storageRoot string) (*MemoryPlan, error)
    MemoryPlanOf merges every agent's memory declaration into the one plan the
    assembly opens, beside the storage section the document states at its top
    level. Every declaring agent must name the same tier and the same engine:
    a shared store read under two different engines would answer one query two
    ways. An engine beside no tier is refused by name: without a durable chain
    query-time embedding has no candidates. A declaring agent that names no
    positive context window is refused too: the window is the size its chain
    folds under, so a chain beside none grows without bound. The two tier
    sources — an agent's memory section and the top-level storage section —
    state one type and one root through the one step that maps a declaration
    onto a storage config. A document that declares neither reports a nil plan,
    which wires no storage face and no embedder.

func NewSkillLoadSink(agent event.AgentID) knowledge.LoadSink
    NewSkillLoadSink mounts a fresh loaded-skill ledger on one agent and answers
    the sink that agent's knowledge surface publishes loaded bodies to. The host
    mounts one sink per knowledge surface it constructs, so a surface rebuilt
    on reload replaces its agent's ledger instead of inheriting the bodies the
    previous generation loaded. The request boundary of the agent reads the
    ledger back through the agent identity, so the bodies a load published enter
    the next request of that agent and no other. A host that mounts no sink
    keeps the load's name-level answer exactly as before.

func SetAttentionClock(now func() time.Time) (restore func())
    SetAttentionClock replaces the clock the attention read face judges a
    notification's validity with and returns the restore of the clock in effect.
    A nil clock restores the wall clock, so a caller that names none reads one
    time axis with every other read of this package.

func NewTierQuerySource(segments *ledger.FileSegmentStore) *tierQuerySource
    NewTierQuerySource attaches the durable read face without landing anything.
    The returned face answers QueryEvents, Event, Reference, Text and GetParent
    on demand and retains no event, parent or vector map between calls.

TYPES

type AgeFoldPlugin struct {
	// Has unexported fields.
}
    AgeFoldPlugin judges the projection of the session the committed fact
    belongs to once its rendered volume passes the window threshold: the process
    detail of the older task turns is due for a fold and the middle band for one
    history summary. The plugin files each judgment as a compress request and
    executes nothing of it, so why material goes is a fact beside the product
    that says what went, and the consumer that reads the request does the
    folding.

    The plugin is an instance of the material flow like any other: it reads
    the fact material and answers an observation, so the pipeline dispatches it
    beside the reflection driver and the commit that grew the projection is the
    trigger. How material folds stays the projection's own rule — the plugin
    judges nothing about it.

func NewAgeFoldPlugin(sessions SessionFolds) *AgeFoldPlugin
    NewAgeFoldPlugin assembles the fold plugin over the session face of one run.
    A nil face answers no session, so an assembly mounted beside none folds
    nothing instead of failing on the first commit.

func (p *AgeFoldPlugin) Material() plugin.Material
    Material declares what this plugin reads, when it reads it and what a
    failed reading leaves behind: one committed fact read after its commit,
    where a failed fold is a named gap and the fact keeps standing.

func (p *AgeFoldPlugin) Name() string
    Name reports the stable name of this plugin instance.

func (p *AgeFoldPlugin) ObserveCommit(ctx context.Context, id event.EventID) error
    ObserveCommit judges the projection of the chain the committed fact belongs
    to once that projection's rendered volume passes the window threshold,
    asks for a checkpoint of that chain and files the judgment of every product
    the fold would mint. The material itself is left as it stands: the consumer
    that reads the judgment does the folding.

    The duty is read-only over the fact and over the projection: a fact whose
    chain registered no projection, a chain whose window names no positive
    token window and a projection still inside its threshold each leave the
    commit as it stands. A failed judgment is reported without rolling the
    commit back. - The presented projection is read first as the cheap gate:
    inside the threshold, the accounting-free view is inside it too,
    so the common commit pays one read and no rebuilt view. - The fold judges
    that accounting-free view, because delivery accounting is presented to the
    model but never counts as the history that trips a fold (foldProjectionOf).
    - The checkpoint is asked for only once both judgments stand: the cheap gate
    names material over the threshold of the presented view, and the fold's
    own report names the material it will actually drop. A request filed at the
    cheap gate alone would take a cut of a chain whose fold minted no product.
    - The window the judgment was made under travels beside the request,
    so the execution folds the material under the declaration that judged it
    even when a binding change lands between the judgment and the execution (see
    CompressionConsumer.pending).

func (p *AgeFoldPlugin) Port() plugin.Port
    Port reports the consumption the plugin serves: one committed fact in,
    one observation out. The observation is the fold the fact may trigger.

type CompressionConsumer struct {
	// Has unexported fields.
}
    CompressionConsumer executes the compression judgments filed on a chain.
    It reads the material one request names, executes the fold the judgment
    already made and files the product, so the projection restores that product
    from the chain instead of folding the material a second time.

    The redline list (3 rules): MUST file at most one product per request:
    the product identity is content-addressed over the judgment. MUST NOT judge
    material of its own: only the requests already on the chain are executed.
    MUST NOT execute a judgment whose material does not stand: it stays pending
    rather than answering a product of other material.

func NewCompressionConsumer(sessions compressSessionSource, products compressProductStore) *CompressionConsumer
    NewCompressionConsumer assembles the consumer over the session replay face
    and the product ledger face of one run. A nil face answers no session and
    files no product, so an assembly mounted beside none executes nothing
    instead of failing on the first commit.

func (c *CompressionConsumer) Execute(ctx context.Context, addr event.Address) error
    Execute runs every judgment of one chain no product answers yet: it reads
    the material the judgment named, folds it and files the product beside it.
    A chain whose projection the run registered none of, and a window naming no
    positive token window, execute nothing — the judgment stays pending as the
    unexecuted judgment it is.

    The pass reads the projection and never judges the material afresh: whether
    material is over its bound is already the request on the chain, and the plan
    only answers which product that request names. - The plan runs under the
    window each judgment was made with, never under the window in effect now:
    a binding change that lands between the judgment and its execution changes
    the next judgment, and the pending one still folds what it judged under the
    declaration that judged it. The plans are taken once per distinct window,
    so an execution owing several judgments under one declaration pays for that
    declaration once. - A judgment a checkpoint restored states no window:
    the cut recorded the judgment and not the declaration behind it, so it is
    judged again under the declaration in effect now instead of being executed
    under a window it never judged by. A re-judged judgment whose plan does not
    name it stays pending, because the material it named does not stand as that
    declaration folds it. - The plan is executed over the accounting-free view
    the production judged (foldProjectionOf): the products name the conversation
    material, and delivery settlement lines stay in the projection the model
    reads. - A history summary covers every settlement fact inside the band it
    folds: settlement lines never count as fold material (foldProjectionOf),
    the summary consumes their accounting beside the turns, and the facts stay
    on the chain readable by identity. - The checkpoint is a pure whole-batch
    preflight, so its survivors equal the entries left by applying that same
    batch. - A judgment the chain already answers is struck before the material
    is summarized: the product identity is content-addressed over the judgment,
    the producer and the fold product key, so the answer is read back by
    identity and the execution costs no model call and no second product. - The
    oldest-band gist is read before the checkpoint, so the survivors a restart
    rebuilds state the text the chain records rather than the mechanical form
    the fold minted. - Every product is filed through the product ledger face,
    which answers the judgment it names: the batch shrinks as it is filed,
    so the account the consumer holds is never one the chain disagrees with.

func (c *CompressionConsumer) Material() plugin.Material
    Material declares what this consumer reads, when it reads it and what a
    failed reading leaves behind: one committed fact read after its commit,
    where a failed execution is a named gap and the judgments on the chain keep
    standing for the next reading.

func (c *CompressionConsumer) Name() string
    Name reports the stable name of this plugin instance.

func (c *CompressionConsumer) NoteProduct(product event.CompressProduct)
    NoteProduct notes one product a chain already carries, so the judgment
    it answers is never executed a second time: this is the restart path,
    where the products of a chain answer judgments the process does not owe yet.
    The account holds the batch still owed and never the answers it read, so the
    note removes the judgment and the answer stays where the chain states it.

func (c *CompressionConsumer) ObserveCommit(ctx context.Context, id event.EventID) error
    ObserveCommit executes the judgments one chain filed that no product answers
    yet: the fact that triggered it names the chain, and every judgment of that
    chain stands where the producer left it.

func (c *CompressionConsumer) Port() plugin.Port
    Port reports the consumption the consumer serves: one committed fact in,
    one execution of the judgments already on the chain.

func (c *CompressionConsumer) Record(addr event.Address, request event.CompressRequest, window FoldWindow)
    Record notes one judgment a producer filed for a chain, beside the window
    the judgment was made under, so the consumer executes it under that
    declaration. A judgment already noted is noted once: the identity is
    content-addressed, so a re-filed judgment is the same judgment.

func (c *CompressionConsumer) Reduce(ctx context.Context, evt event.Event) error
    Reduce folds one committed compression fact into the account this consumer
    derives: a judgment the chain carries is a batch the consumer still owes,
    and a product answers the judgment it names, whichever process committed it.
    The fold is the consumer's whole derivation face — the live commit and the
    rebuild of a chain past its cut both drive it — so a restarted run reads the
    judgments the chain filed instead of waiting for the material to be judged a
    second time, and a judgment a product answers executes nothing.

    The fold starts no work: the judgments it seats wait for the observation
    duty of this consumer (Execute), which the recovery never drives.

type DeliveryLedger struct {
	// Has unexported fields.
}
    DeliveryLedger is the delivery ledger of one assembled run (design D9):
    the read-back face of the delivery account, projecting by source event and
    by target the delivery facts the run committed. The account is the derived
    state the checkpoint states; the ledger reads it back and holds no state
    of its own, and the tier the run keeps makes the facts durable — so a query
    never parses a body: the four entries, the identity and the type of the fact
    are all it reads.

func (l *DeliveryLedger) BySource(source event.EventID) ([]DeliveryRecord, error)
    BySource reports the deliveries one source event is accounted for: every
    target the event reached, each beside its own identity and receipt.

func (l *DeliveryLedger) ByTarget(addr event.Address) ([]DeliveryRecord, error)
    ByTarget reports the deliveries one address received, whichever family
    carried them.

func (l *DeliveryLedger) Records() ([]DeliveryRecord, error)
    Records reports every delivery the run accounts for, ordered by source
    event, then by target and identity, so two reads of one chain answer the
    same order. One identity answers one record: a repeated delivery of the
    identity the chain already holds lands no second fact and therefore no
    second record. A durable chain that could not be read answers a named error
    instead of a partial view.

func (l *DeliveryLedger) Refusals() ([]DeliveryRefusal, error)
    Refusals reports every attempt the run turned away, ordered by source event,
    then target, then identity and category, so two reads of one chain answer
    the same order. The attempts are read from the same account as the landings,
    so a refusal is queryable after the fact rather than only from the sentence
    the caller was answered with.

type DeliveryRecord struct {
	// Source is the event the delivery is filed under.
	Source event.EventID
	// Target is the address the delivery reached.
	Target event.Address
	// Identity is the canonical identity the delivery is deduplicated under.
	Identity string
	// Receipt is the receipt the delivery stands at.
	Receipt string
	// FactType is the frozen type of the fact that carried the delivery.
	FactType string
}
    DeliveryRecord is one single-target delivery of one run: the source event
    it is filed under, the target it reached, the identity it is deduplicated
    under, the receipt it stands at and the type of the fact that carried it.
    The fact type keeps the two delivery families apart — an agent's own body
    is an external input and a framework state change is a task settle — while
    every other field is read through the same four entries for both.

func (r DeliveryRecord) Meta() map[string]string
    Meta reports the four delivery entries of one record under the frozen keys,
    so two records of different families are compared and consumed by the same
    vocabulary instead of by the shape of the fact behind them.

type DeliveryRefusal struct {
	// Source is the event the attempt is filed under.
	Source event.EventID
	// Target is the address the call named, which the body never reached.
	Target event.Address
	// Identity is the identity the attempt is deduplicated under.
	Identity string
	// Receipt is the receipt the attempt stands at: denied, or broken for a round that
	// could not be put back.
	Receipt string
	// Category is the stage that turned the body away.
	Category string
}
    DeliveryRefusal is one attempt the delivery face turned away: the source
    event it is filed under, the target the call named, the identity it is
    deduplicated under, the receipt it stands at and the stage that turned the
    body away.

type DiagnosticFace struct {
	// Subsystem names the face this reading belongs to.
	Subsystem DiagnosticSubsystem
	// Open reports whether the face is open: its switch was on and the
	// assembly wired the subsystem behind it.
	Open bool
	// Available reports whether the assembly wired the subsystem behind the
	// face; a face beside no wiring stays closed whatever the switch says.
	Available bool
	// Reason names the state of the face instead of leaving a zero reading to
	// be mistaken for an idle subsystem.
	Reason string
}
    DiagnosticFace reports the state of one optional diagnostic face: the
    subsystem it belongs to, whether its switch opened it, whether the assembly
    wired the subsystem behind it, and the named reason of the reading.

type DiagnosticLifecycle struct {
	// Closing reports whether the close of this run has begun.
	Closing bool
	// Recovered lists one entry per task the startup fold covered.
	Recovered []DiagnosticRecovery
	// Reconciliation is the delegation ledger reading.
	Reconciliation DiagnosticReconciliation
}
    DiagnosticLifecycle is the host lifecycle reading: whether the close of this
    run has begun, the tasks the startup fold restored, and the reconciliation
    face the close settles delegated terminals through.

type DiagnosticReconciliation struct {
	// Wired reports whether the run carries a delegation ledger attached to
	// its close gate.
	Wired bool
	// Booked counts the fresh admissions the ledger still lands.
	Booked int
}
    DiagnosticReconciliation is the delegation ledger reading the close lands
    admitted call terminals through.

type DiagnosticRecordingLoss struct {
	// Kind names the record kind the failed write belonged to.
	Kind string
	// ID is the identity of the record the failed write belonged to.
	ID string
	// Reason is the named failure that stopped the write.
	Reason string
}
    DiagnosticRecordingLoss is one training record the production points could
    not write: the record kind and identity beside the named failure.

type DiagnosticRecovery struct {
	// TaskID is the task the durable chain covers.
	TaskID event.TaskID
	// Owner is the owner the admission material resolved against.
	Owner event.AgentID
	// Status is the status the chain folds to.
	Status task.Status
	// Recovered reports whether the task was rebuilt.
	Recovered bool
	// Refusal names why a chain rebuilt nothing.
	Refusal string
}
    DiagnosticRecovery is one restored task of the startup fold: the identity it
    was admitted under, the owner it resolved to, the status its chain folds to,
    whether it was rebuilt, and the named refusal beside a chain that rebuilt
    nothing.

type DiagnosticReflection struct {
	// Face is the switch and wiring reading of this subsystem.
	Face DiagnosticFace
	// Publication is the generation the sole publication entry currently holds.
	Publication state.Publication
	// Watermark is the reflection watermark reading.
	Watermark DiagnosticWatermark
}
    DiagnosticReflection is the reflection and self-evolution reading: the
    publication account of the run beside the reflection watermark of its anchor
    store.

type DiagnosticReport struct {
	// Instance is the identity of the assembled runtime this reading covers.
	Instance event.InstanceID
	// Switches are the diagnostic switches the reading was taken with.
	Switches DiagnosticSwitches
	// Query is the unified runtime map: the projection reading every section
	// above is derived from, opened whatever the switches say.
	Query query.Snapshot
	// Reflection is the reflection and self-evolution reading.
	Reflection DiagnosticReflection
	// Training is the training record reading.
	Training DiagnosticTraining
	// Telemetry is the post-commit observation reading.
	Telemetry DiagnosticTelemetry
	// Lifecycle is the host lifecycle reading.
	Lifecycle DiagnosticLifecycle
}
    DiagnosticReport is one diagnostic reading of the host: the unified runtime
    map under the caller's scope beside the optional faces the switches opened
    and the lifecycle reading of the run.

type DiagnosticSubsystem string
    DiagnosticSubsystem names one diagnostic face of the host beside the unified
    runtime map.

const SubsystemReflection DiagnosticSubsystem = "reflection"
    SubsystemReflection names the reflection and self-evolution face.

const SubsystemTelemetry DiagnosticSubsystem = "telemetry"
    SubsystemTelemetry names the post-commit observation face.

const SubsystemTraining DiagnosticSubsystem = "training"
    SubsystemTraining names the training record face.

type DiagnosticSwitches struct {
	// Reflection opens the reflection and self-evolution face.
	Reflection bool
	// Training opens the training record face.
	Training bool
	// Telemetry opens the post-commit observation face.
	Telemetry bool
}
    DiagnosticSwitches names the diagnostic faces the host was started with.

    The unified runtime map carries no switch: it is the runtime's own read face
    and stays readable while every switch below is off. Each switch below opens
    one optional face over the subsystem the assembly actually wired.

type DiagnosticTelemetry struct {
	// Face is the switch and wiring reading of this subsystem.
	Face DiagnosticFace
	// Observer reports whether the assembly carries an observation face.
	Observer bool
	// Presentations counts the After pass presentations the run took.
	Presentations int
	// Views counts the rendered views those presentations carry.
	Views int
	// Gaps counts the visible observation gaps those presentations carry.
	Gaps int
}
    DiagnosticTelemetry is the post-commit observation reading: the observer
    wiring beside the presentations the run handed to its read face.

type DiagnosticTraining struct {
	// Face is the switch and wiring reading of this subsystem.
	Face DiagnosticFace
	// Recorder reports whether the assembly carries a training recorder.
	Recorder bool
	// Snapshots counts the request snapshots the run holds.
	Snapshots int
	// Losses lists the records the production points could not write.
	Losses []DiagnosticRecordingLoss
	// Feedback is the attribution of the mounted feedback face, and nil beside
	// no mounted face.
	Feedback *rl.FeedbackAttribution
}
    DiagnosticTraining is the training record reading: the recorder wiring, the
    request snapshots the run holds, the explicit recording loss account and,
    beside a mounted feedback face, the attribution of the submissions it took.

type DiagnosticWatermark struct {
	// Wired reports whether the assembly carries an anchor store.
	Wired bool
	// Established reports whether the watermark was read from the store.
	Established bool
	// Moment is the watermark the store holds; the zero moment marks a store
	// with no consumed turn yet.
	Moment time.Time
	// Reason names an unestablished watermark instead of answering a fresh one.
	Reason string
}
    DiagnosticWatermark is the reflection watermark reading: the moment the last
    consumed reflection turn advanced it to, read from the anchor store that
    persists it.

type FoldWindow struct {
	// ContextWindow is the session context size the chain presents, in tokens.
	ContextWindow int
	// CompressThreshold is the share of that window the replayed projection may
	// fill before the age fold runs.
	CompressThreshold float64
	// KeepRecentTasks is the number of recent task turns the age fold keeps whole.
	KeepRecentTasks int
}
    FoldWindow is the session window one session chain registered: the context
    window the chain is replayed into, in tokens, and the fold settings the
    declaration gave that window. The unset settings read their declaration
    defaults when the window is normalized, so a declaration naming only its
    context window folds under the default share of its own window.

func (w FoldWindow) VolumeThresholdBytes() int
    VolumeThresholdBytes reports the rendered volume a projection of this window
    may carry before an age fold is due, in bytes: the share of the window the
    declaration allows, converted at the one character-to-token ratio the budget
    assembly packs requests under, so the fold fires where the assembly would
    start degrading the projection rather than after it already had. A window
    naming no tokens reports no threshold, and a fold read under it never fires.

    The threshold bounds the conversation alone. The delivery settlement
    receipts a projection carries beside it state what the host owes and how far
    a delivery got: they are presented to the model, but they are not a turn,
    so they neither spend this threshold nor make the material beside them fold
    sooner. A receipt leaves the projection with the turns it arrived beside,
    covered by the fold that overtakes them (see coverSettlementFacts).

type GenHostSpec struct {
	// Document is the host document the generation was read from: the tool
	// declarations, skill roots, read roots and file faces the generation's
	// native face is built from.
	Document *hostDocument
	// Timeout is the request timeout the models of the generation run under.
	Timeout time.Duration
	// RiskRules is the ordered risk table the governance face of the generation
	// opens over.
	RiskRules []governance.ToolRiskRule
	// Telemetry is the observation section the generation declares.
	Telemetry config.TelemetrySpec
}
    GenHostSpec is the host document dialect one candidate generation is
    published under: the values a host document states beside the shared
    declaration the core reads. The generation-scoped consumers of the host read
    the spec of the generation they build here, so one builder never answers for
    another document.

type GenerationConsumer struct {
	// Name is the consumer's registered name.
	Name string
	// Exclusive is the frozen key of its exclusive registration in one
	// generation, in the form "gen:<id>:<consumer>".
	Exclusive string
	// Registered reports whether the generation the run serves carries that
	// exclusive registration: a consumer that acquired nothing exclusive
	// registers none, and a consumer a generation never built carries none
	// either.
	Registered bool
}
    GenerationConsumer is one consumer of the generation-scoped registry as the
    run reports it: the name its registration is keyed by, the frozen key its
    exclusive registration takes in one generation, and whether the generation
    the run serves carries that registration.

type GenerationFaces interface {
	// Face reports the composed natives of one generation, and false beside a
	// generation the source never built.
	Face(gen state.Generation) (map[event.AgentID]NativeAgent, bool)
}
    GenerationFaces reports the per-generation native face of every declared
    agent of one generation. A generation-scoped consumer builds the face of a
    candidate generation from the declaration that generation publishes, and
    the publication path reads it here when it composes the candidate binding:
    the model of an agent is the shared native that survives every switch,
    while the tools, skill roots, read root, file surface and reflection scope
    are the face of exactly one generation.

type HeldDelivery struct {
	// ID names this hold and is the identity ApproveDelivery and
	// RefuseDelivery resolve.
	ID string

	// Delivery is the semantic the ruler held.
	Delivery plugin.Delivery

	// HeldAt is the moment the host recorded the hold.
	HeldAt time.Time
}
    HeldDelivery is one outbound body the review plugin held before the sending
    plugin delivered it: the identity an approval or refusal names, the delivery
    semantic the ruler read, and the moment the hold was recorded.

type Host struct {
	// Has unexported fields.
}
    Host is the assembled runtime of one host document: the run the entry
    drives, the scheduled reflection beside it and the two loopback endpoints
    a supervisor and an inbound channel reach. The host holds no application
    concept of its own: every channel identity, approval ruling and delivery
    target arrives through the options and the invocation address.

func (h *Host) ApproveDelivery(ctx context.Context, id string) error
    ApproveDelivery re-delivers one held body exactly once: the body is sent to
    the target it named, and the hold is consumed, so a repeated approval names
    no hold and delivers no second copy. A send the channel refuses restores the
    hold for a later decision and is reported to the caller; a definite refusal
    also re-enters the redrive, so an approval that meets a transient outage is
    carried by the same bounded backoff the live path uses.

    The receipt of the approval lands only after the send it confirms returned:
    a receipt the account refuses leaves the obligation owed and answers the
    landed delivery by name, so the caller learns the body reached the channel
    and the account did not — a restart delivers the body once more, which is
    the one extra copy an unconfirmed receipt tolerates.

func (h *Host) Close(ctx context.Context) (first error)
    Close stops injection into this host, quiesces the run it drives and only
    then stops the consumers, the settle driver and the facilities behind them.
    One deadline bounds the quiesce and the run close behind it, so a cancelled
    caller never abandons the run close half-way. Every stop here is a join:
    a consumer set, a driver and a face answer only once the writers they
    cancelled returned, so the writer barrier this close reads is a barrier
    over writers that are truly stopped — a segment a cancelled decision
    still unwinds is landed by that loop before the close reads its stop,
    never after the close returned. A repeated close reports the first result
    and runs no second quiesce; a close that follows a bare quiesce still stops
    the facilities that quiesce left running. - Every facility behind the run
    is torn down however the close ended: a close that could not judge the run
    still stops its servers, seals the trajectory, stops telemetry and releases
    the execution face, and a broken judgment is what a repeated close reports.
    - The producers stop before the host declares itself halted: only past their
    join does a closed host refuse a delivery, so what a stopping producer
    hands in is settled instead of dropped. - The report of the run close is
    folded in whichever way that close ended, so the two faces of one close
    never disagree. - The redrive stops before the drain starts: a send that
    starts after the quiesce would land on a chain the close is already judging,
    and an attempt already in flight finishes the send it began and records its
    own state.

func (h *Host) CloseReport() agent.DrainReport
    CloseReport reports the state the last close of this host ended in, beside
    the work it could not settle.

func (h *Host) FaceAddr() string
    FaceAddr reports the address the loopback endpoints listen on, and an empty
    address beside a host that serves none.

func (h *Host) HeldDeliveries() []HeldDelivery
    HeldDeliveries reports the bodies the host owes a target before delivery:
    the holds the review plugin parked and the redeliveries a refused send owes,
    oldest first, across every chain the host owes. The result is a copy the
    caller owns: reading here changes no hold, and only ApproveDelivery or
    RefuseDelivery resolves one. The table is rebuilt from the settlement
    facts on every boot, so a hold survives a restart under the identity it was
    recorded with.

func (h *Host) Invoke(ctx context.Context, req InvokeRequest) (agent.Turn, error)
    Invoke drives one invocation through the resident instance of its address:
    the input commits as the facts of its session, the instance of that address
    pulls the message with whatever else arrived, batches them into one model
    request, and the call answers with the aggregated turn of the segment that
    consumed it — a second entry whose message the same segment consumed answers
    the same turn. The segment identity the answer carries is the one the
    instance minted, never the arrival identity the caller named: the address is
    driven by its instance and by nothing beside it.

    An invocation at the user address of the entry agent delivers the fresh
    assistant output through the message sender from the delivery face of
    that instance, once per closed segment, so an entry that only waits on the
    segment never delivers a body a second time. Every other declared agent's
    address is driven headless: its answer stays on its own chain. The entry
    agent and the declared agent set are read from the generation in effect:
    a reload that moves the entry speaks for the next turn, while a turn already
    running keeps the entry it was admitted under, and an address the generation
    removed answers new input by name.

func (h *Host) Quiesce(ctx context.Context, req agent.CloseRequest) (agent.DrainReport, error)
    Quiesce stops injection into this host and runs it to its fixed point:
    no external input is admitted, the work the run already accepted converges,
    the derived turns those accepted obligations owe keep running, and no
    consumption stays unconfirmed. The consumers and the settle driver stay
    mounted for the whole quiesce, because the derived work is driven through
    them.

    A host that reached rest answers Quiesced; one that spent its timeout with
    work still on the chain answers Cut, which is a normal return because the
    remaining work is on the chain and a restart resumes it; and one whose
    criterion could not be read answers Broken. The redline list (4 rules):
    MUST refuse external input before the first read of the rest criterion. MUST
    admit the derived turns an accepted obligation owes for the whole quiesce.
    MUST NOT report a run at rest while a consumer still flies or a writer has
    not stopped. MUST answer a cancelled caller as Cut where the run stands:
    the criterion is read beside a context that does not carry the caller's
    cancellation.

    - The close's own drain path is the one offer a delivery a live path refused
    receives: its task account still owes the notification, and no retained
    offer stands beside it. The delivered notice stays unconsumed on the mailbox
    account until its follow-up turn lands, so the criterion re-read above
    cannot report the run at rest beside work this released.

func (h *Host) RefuseDelivery(ctx context.Context, id string) error
    RefuseDelivery discards one held body: nothing is delivered, the hold is
    consumed, and an audit feedback fact without a model payload records the
    refusal at the target address. The settlement fact records the refusal as
    well, so no later boot owes the body again.

    Both commits are checked before the refusal publishes: a receipt or an audit
    fact the chain refused answers the caller by name and leaves the body in the
    review table, so a refusal no account accepted is never read as a decision.

func (h *Host) Rejections() []state.Rejection
    Rejections reports the feedback fact of every notification a target refused,
    as the state account of this host holds it: the notification each refusal
    answers beside the routing it was offered to and the reason the target gave.
    A refusal is a consumption result, so it is the diagnostic face of what the
    account already answered rather than a second criterion of the close.

func (h *Host) Reload(ctx context.Context) (hostReloadReport, error)
    Reload reads the configuration source again, commits the declaration
    the load produced as one fact of the configuration chain, and builds the
    candidate from the declaration the chain carries: the file is the edit
    surface, the chain is the ledger one publication consumes. It publishes
    through the one entry, files the configuration facts the move judged and
    records the result of the attempt on the chain, so the receipt is the fact
    the chain holds and never a self-report.

    A load or declaration failure, a structural refusal, a restart-required
    move, a refused publication or an install that did not take effect each
    files a result fact and leaves the running binding, the document in
    effect and the generation where they were. One attempt files one outcome:
    the result fact states what the attempt took into service, and a failure
    that follows a generation this attempt published reaches the caller beside
    that result instead of being filed as a contradicting refusal of the same
    attempt. An added agent is constructed through the same native path Boot
    ran, and its lease is mounted only once the generation that declared it
    published: a refused reload attaches nothing.

    - A candidate is published under the host dialect of its own document: the
    skill roots, the read root, the tool declarations, the request timeout, the
    risk table and the observation face are the sections the shared declaration
    does not carry, so the attempt claims them beside the declaration the chain
    is about to publish and the generation-scoped consumers read that claim.

func (h *Host) Run() *Run
    Run reports the assembled run the host drives.

type HostOption func(*assemblyConfig)
    HostOption configures one Boot call. It is the host-facing name of the
    assembly option, so the host protocol's option type is declared here rather
    than borrowed by alias.

func WithDeliveryRuler(ruler plugin.DeliveryRuler) HostOption
    WithDeliveryRuler attaches the review plugin's delivery face: the host rules
    every outbound body through it before the sender is called. A host beside no
    ruler delivers every body, so the default review allows every delivery.

func WithSender(sender MessageSender) HostOption
    WithSender attaches the outbound message face every turn output of the host
    is delivered through.

type InvokeRequest struct {
	// InvocationID identifies the responsibility range.
	InvocationID event.InvocationID
	// Address is the explicit agent session address of the range; it is never
	// defaulted to a most-recent session.
	Address event.Address
	// Episode names the application's own episode boundary the range belongs
	// to. It is read from this input alone and never guessed from a session or
	// a trace: a range that names no episode records no episode.
	Episode event.EpisodeID
	// TriggerSource is the trigger-source stamp every input fact of the range
	// carries. An empty stamp records none, so an assembly that names no
	// lineage behaves exactly as it did before the stamp existed.
	TriggerSource string
	// Input is the native input of the range, in the order the caller admits it.
	Input []model.Message
	// InputMeta carries the per-message metadata of Input, one entry per
	// message in the same order; a nil entry stamps nothing, so a caller that
	// names none behaves exactly as it did before the face existed.
	InputMeta []map[string]string
}
    InvokeRequest is one invocation admitted at the assembly entry: the
    responsibility range identity, the explicit agent session address it belongs
    to, the application's own episode boundary it belongs to and the native
    input messages ready for its first decision.

    The redline list (4 rules): MUST read the episode boundary from this input
    alone. MUST keep the input in the order the caller admits it. MUST NOT
    default the address to a most-recent session. MUST NOT derive an address or
    an episode from a session or a trace.

type MemoryPlan struct {
	// Has unexported fields.
}
    MemoryPlan is the merged memory declaration of one organization: the one
    storage tier every declaring agent shares and the one semantic engine its
    recall vocabulary generates embeddings under. The plan is resolved once
    at assembly and caches the binding it built, so the storage face and the
    retrieval face of one run run over the one embedder.

func (p *MemoryPlan) Embedder() (memory.Embedder, error)
    Embedder reports the binding candidate queries call on demand: the core
    default implementation over the declared engine, built on the first call and
    cached so one run runs over one binding. A plan beside no engine reports no
    embedder, which is the keyword-only retrieval.

func (p *MemoryPlan) Engine() *config.EngineSpec
    Engine reports the merged semantic engine, or nil beside no engine.

func (p *MemoryPlan) Storage() *ledger.StorageConfig
    Storage reports the storage tier the plan opens, or nil beside no tier.

type MessageSender interface {
	// Send delivers one body to the target address.
	Send(ctx context.Context, target event.Address, content string) error
}
    MessageSender is the outbound message face the host delivers turn output
    through: one body, one explicit address, and the delivery outcome reported
    to the caller.

    The redline list (3 rules): MUST deliver the body to the explicit address
    the host names. MUST NOT resolve a target from a most-recent session or from
    the body. MUST NOT report a refused delivery as a delivered one.

type ModelLeaseOption func(*leaseState)
    ModelLeaseOption configures the model lease one agent is assembled with.

func WithLeaseRebuild(rebuild func(version string) (model.Model, error)) ModelLeaseOption
    WithLeaseRebuild names the rebuild step a model configuration change runs:
    the step receives the version the change asks for and answers the model
    that version is installed as. A rebuild that fails installs no version,
    and the lease keeps the version in effect.

type NativeAgent struct {
	// Model is the native model of the agent; a nil model refuses the assembly.
	Model model.Model
	// Tools lists the native callable tools of the agent.
	Tools []trpctool.CallableTool
	// Plugins lists the plugin instances the agent's binding generation
	// carries: the one Before pass grades and the After pass presents every call
	// of that generation over these instances, in the declared order.
	Plugins []plugin.Instance

	// Has unexported fields.
}
    NativeAgent is what the embedding process contributes for one declared
    agent: the native model the agent runs against and the native tools visible
    to it. The assembly registers those tools through the task registration
    wrapper before the binding is published, so every call is admitted and
    settled through the task face.

    The redline list (4 rules): MUST register every declared tool through the
    task wrapper before the binding is published. MUST refuse the assembly by
    name when the declared model is nil. MUST NOT replace, cache or reorder the
    tools and plugin elements the host declares. MUST NOT let a native tool run
    beside the admission the task face keeps.

type Option = HostOption
    Option configures the formal assembly at construction. It is the assembly
    name of the host option: one config struct, so the manual and the host entry
    accept the same constructors.

func WithApprovals(approvals *approval.ApprovalManager) Option
    WithApprovals attaches the approval book a host document's risk table grades
    through: a document that declares risk_rules is opened as a policy over this
    book, so a call at the critical grade registers one approval request and
    parks in the approval wait, and the book stays the one external approvers
    rule through. An assembly beside no book keeps the named refusal of the
    critical grade instead of parking anything.

func WithApprover(approve task.Approver) Option
    WithApprover attaches the approval ruling every call admitted through the
    registration wrapper of this assembly is decided under. A policy attached
    through WithPolicy occupies this seat instead: the pre-execution ruling then
    comes from that policy alone and this approver is not consulted.

func WithCapture(capture rl.Capture) Option
    WithCapture attaches the trajectory capture this assembly fixes each request
    view through, admits each observed attempt through and seals each turn
    through. The capture must be scoped, because the loop hands a decision's
    view material per request and the capture fixes the snapshot against that
    view; a capture beside no scope is refused by name at assembly.

func WithEmbedder(embedder memory.Embedder) Option
    WithEmbedder attaches the binding the retrieval face calls only while
    a query scores its candidates. An assembly beside no embedder calls no
    embedding at all: recall answers through the keyword leg alone and behaves
    exactly as it did before the embedding existed. The binding is used on
    demand and never owns a runtime vector table.

func WithEnforcement(grade governance.Enforcement) Option
    WithEnforcement names the enforcement grade this assembly admits calls
    under. The zero grade behaves as the warn grade beside no approver: a call
    is admitted for execution. The strict grade beside no approver refuses the
    call before any execution instead of admitting it by default.

func WithExecManager(manager *tagentexec.Manager) Option
    WithExecManager attaches the execution resource ledger this assembly
    acquires through and explains its registered leases by: a declaration
    that grants the exec face acquires through this ledger under the monitor
    rhythm its own declaration fixes, and the blocker explanation read of
    the run reports each registration beside the retention facts the ledger
    records under its key. The ledger also mounts the execution consumer on the
    generation-scoped registry, so every published generation rebuilds its exec
    instance over this ledger's executor and options. An assembly beside no
    ledger still explains its task and notification blockers, refuses to explain
    a registered lease by name, and refuses a call of the granted exec face by
    name instead of starting anything.

func WithGenerationConsumer(reg state.GenRegistration) Option
    WithGenerationConsumer mounts one consumer on the generation-scoped registry
    of this assembly: the consumer answers the builder of its per-generation
    instance, the publication path rebuilds it for every candidate generation
    without naming the consumer, and the order the options are applied in is the
    order the registry builds.

      - The builder owns the whole life of its instance: it constructs the
        instance, installs it as the face the candidate's binding construction
        reads, and answers the exclusive resources it acquired beside the
        restore that puts the previous face back; a builder that acquires
        nothing exclusive answers a nil resource ledger and is registered
        nowhere.
      - Only the process-private resources of one generation enter that ledger:
        an external durable resource survives the switch and is re-probed
        by the next generation, and a shared native is reused as it stands,
        so a retirement releases neither.

func WithGenerationFaces(source GenerationFaces) Option
    WithGenerationFaces wires the source of the per-generation native face.
    A run assembled beside none composes every candidate over the natives its
    caller handed over, which is the shape a caller that owns its own agent
    materials reads; a host wires the consumer that rebuilds the face from its
    document.

func WithGovernance(governance state.Governance) Option
    WithGovernance attaches the governance every publication of this assembly
    is decided under. The formal assembly carries no stand-in governance: an
    assembly beside no governance is refused by name before anything is built.

func WithMemoryPlan(plan *MemoryPlan) Option
    WithMemoryPlan opens the merged memory declaration of one organization: the
    storage tier every declaring agent shares, the embedding binding its recall
    vocabulary generates its vectors under and the retrieval tuning its engine
    names. The plan is resolved once, so the storage face and the retrieval face
    of this assembly run over the one binding it built. An assembly beside no
    plan keeps the faces its other options state, exactly as it did before the
    plan existed.

func WithModelLease(agentID event.AgentID, lease *rl.ModelLease, opts ...ModelLeaseOption) Option
    WithModelLease attaches the model lease of one agent to this assembly:
    the agent's binding carries the lease's stable model handle instead of the
    model the host contributed, every committed model configuration change owned
    by the agent is consumed by the lease observer mounted on its pipeline,
    and the lease's rebuild-publication-installation order decides whether
    the requested version takes effect. A rebuild and a publication entry are
    configured through the model lease options; a lease attached beside no
    rebuild refuses every change at that step by name.

    The lease agent must be declared by the assembly's declaration: the
    declaration is the authorization, and a lease beside no declared agent is
    refused by name.

func WithPlugins(build func(*Run) ([]plugin.Instance, error)) Option
    WithPlugins appends one builder of the run-level plugin instances
    every agent generation carries: an event-driven face attached here
    observes every commit of the run, whichever agent session committed it,
    exactly as a contributed instance observes the commits of its own agent.
    Each builder runs once per assembly, in the order its option was applied,
    after the watermark gate is established and before the first publication,
    and the run-level set is the answers of the builders in that order. A reload
    publishes a new generation of the generation-scoped consumers and leaves
    this set in place, so changing it takes another boot.

    - A builder that fails stops the sequence: the failure names the position
    it holds beside the cause it answered, and no instance any builder answered
    reaches the run.

func WithPolicy(policy plugin.Governor) Option
    WithPolicy attaches the governance policy the calls admitted through the
    registration wrapper of this assembly are ruled by when the published
    pipeline declares no Governor of its own: the ruling consumes the one Before
    pass the call carries — the final call beside the risk grade its risk
    faces rendered — exactly once per call, before any execution. A Governor a
    published pipeline declares is the ruling of that pipeline's calls instead,
    so this policy is the default a declaration supersedes rather than a second
    ruling beside it. A refused call is turned away before any execution with
    its named paired result, and a held call parks in the approval wait.

func WithRecorder(recorder rl.Recorder) Option
    WithRecorder attaches the training record pipeline this assembly derives
    its attempt records through: the run admits a decision's request view and an
    attempt's reduced outcome once, and the pipeline writes one attempt record
    per admission exactly as the attempt observed it, so a recorded outcome
    is never re-derived beside the model's own. The episode boundary and the
    stored input of a decision are not observed at this admission: a pipeline
    that needs those derives them from the capture's evidence beside the chain
    the run keeps. A write the recorder refuses is counted in the explicit
    recording-loss account of the run instead of being dropped silently.

func WithReflectionAnchors(path string) Option
    WithReflectionAnchors points the reflection face of this assembly at the
    anchor record its watermark is read from: the store owns that record and
    answers the watermark the diagnostic reading reports. An assembly beside
    no path carries no reflection anchor store, and its reflection face reports
    that absence instead of a watermark of its own.

func WithStateSlice(holder state.Stateful) Option
    WithStateSlice appends one consumer's recoverable state to this assembly:
    the holder mounts on the run's state seam before the boot restore runs,
    through the same StateRegistry.Register a consumer mounts with after boot,
    so a checkpoint stating the slice restores into this holder instead of
    failing as a slice no holder mounts. Slices append in the order the options
    are applied, so the wiring renders the same order and the same bytes.

    - The holder states and restores its own payload; the assembly interprets
    none of it and names no consumer. - A holder naming no state, and a
    name another slice already owns, refuse the assembly by name instead of
    overwriting a slice a consumer owns.

func WithStorage(cfg ledger.StorageConfig) Option
    WithStorage opens the named storage tier for this assembly and stores the
    task facts through it: every fact the run commits lands on the tier's own
    fact log, and the chains that log already holds are folded back at assembly.
    An assembly beside no storage keeps its facts in memory and restores
    nothing.

func WithTelemetry(observer plugin.Observer) Option
    WithTelemetry attaches the post-commit observation face this assembly
    observes every committed fact through: the fact is read back from the
    committed ledger unchanged and handed to the observer, so the observation
    is a read-only attachment to facts that already committed and never a second
    source of truth beside that ledger.

type RecallPort struct {
	// Has unexported fields.
}
    RecallPort is the late-bound recall read face a host assembles its recall
    tools over: the tools are constructed before the run exists, so every face
    is bound to the assembled run once the assembly returns. A call before that
    binding answers the named refusal of the recall surface instead of an empty
    page that would read as "nothing was found".

    The port carries the read faces the tools consume and forwards each to the
    face the run wires: the retrieval port, the durable query source and the
    scoped original store of the storage tier. The parent reader is bound with
    the other faces after assembly, never held as a second relation graph.

func NewRecallPort(embedder memory.Embedder) *RecallPort
    NewRecallPort opens the port over the embedding binding the recall tools are
    built with. Every other face, including the parent reader, is attached by
    Bind.

func (p *RecallPort) Bind(r *Run)
    Bind attaches the read faces of the assembled run.

func (p *RecallPort) ChainFailure(key event.EventID) error
    ChainFailure names why the bound table answers no readable event for one
    key, so a corruption reaches the exact read instead of being answered as an
    absent event. The port forwards the face its bound table carries and answers
    the empty nil when that table names no failures.

func (p *RecallPort) Event(key event.EventID) (memory.EventReference, bool)
    Event answers the reference of one event through the bound table.

func (p *RecallPort) GetParent(key event.EventID) (event.EventID, error)
    GetParent forwards one parent read to the durable reader bound after
    assembly.

func (p *RecallPort) GetScoped(ctx context.Context, key event.EventID, scope ledger.ReadScope) ledger.RecallResult
    GetScoped answers one original read through the bound scoped original store.

func (p *RecallPort) QueryEvents(ctx context.Context, opts memory.QueryOptions) ([]memory.EventReference, error)
    QueryEvents answers the event references one query matches through the bound
    durable query source.

func (p *RecallPort) ReadSegmentScoped(ctx context.Context, key event.EventID, scope ledger.ReadScope, req ledger.SegmentRequest) (ledger.SegmentResult, error)
    ReadSegmentScoped answers one segment read through the bound scoped original
    store.

func (p *RecallPort) Reads() recall.Reads
    Reads reports the read face this port wires for the recall tools:
    the retrieval port, the embedding binding and the table and original store
    of the bound run, beside its parent reader. A face the deployment wires
    nothing for stays absent, so the tool that needs it refuses by name instead
    of answering an empty result.

func (p *RecallPort) Reference(key event.EventID) (ledger.OriginalRef, bool)
    Reference answers the original reference one event carries through the bound
    table.

func (p *RecallPort) Search(ctx context.Context, query search.Query) (search.Result, error)
    Search answers one retrieval through the bound face.

type RequestSnapshotRecord struct {
	// Decision is the decision whose request the snapshot was fixed for.
	Decision event.DecisionID
	// Snapshot is the safe fixed copy of what the model actually saw.
	Snapshot rl.RequestSnapshot
}

    RequestSnapshotRecord is one safe request snapshot kept beside the decision
    whose request it was fixed for: the decision identity of that request and
    the snapshot itself.

type Run struct {
	// Has unexported fields.
}
    Run is the assembled runtime of the minimal entry: the shared faces,
    the sole publication entry, the execution loop over them, the fact ledger
    the tool results are recorded in, and the close and read faces the public
    SDK drives the runtime through. Every face it reads is read from the owner
    that already holds that fact, so the run keeps no second copy of the live
    scene; the one part of the scene it holds in its own right is the session
    transcript, which is the execution scene's read-out face rather than a
    copy of what an owner holds. The serializable scene is its facts beside
    its configuration, never a snapshot of the conversation body: the durable
    fact chain carries what survives a restart, and the body a later process
    reads back is recovered by replaying that chain instead of restoring a body
    snapshot kept beside the facts.

    The redline list (4 rules): MUST borrow through the sole publication entry
    and carry that generation's retirement drain. MUST read every face from
    the owner that already holds the fact. MUST NOT keep a second live copy of
    the scene inside the run. MUST NOT admit new input past the gate the close
    already closed.

func (r *Run) ActiveSessions(agentID event.AgentID) []event.Address
    ActiveSessions reports the complete addresses this run has established,
    filtered by agent: the live bindings a cross-session delivery resolves
    against, ordered by agent and session so the same scene always answers the
    same list.

func (r *Run) AttachReplay(chain agent.RequestChain, window FoldWindow, projection *replay.ReplayProjection) error
    AttachReplay registers the replayed projection of one agent session chain
    on this assembly: every request of that chain carries the chain's window
    assembly in front of its transcript, mapped under the frozen event-type→role
    table. The entries a registration carries were replayed from the chain,
    so they are ended material and are presented at once; the facts the run
    commits from here on present themselves once their range ends. A chain that
    names no session is refused by name: assembling one would join every user of
    the partition into one transcript. A window of no tokens is accepted as the
    no-budget window it means: the requests present the whole projection with no
    budget bound, and the age fold measures against the default window instead
    of none. The registration is kept under the full address the chain names,
    so every request of that address reads its own chain's material and
    never the chain of another agent sharing the session id. A chain naming
    no agent registers the material every user of the session presents (see
    attachScopedReplay for the chains this run commits).

func (r *Run) Checkpoint(ctx context.Context) (event.EventID, bool, error)
    Checkpoint takes one checkpoint of the whole run now and files the fact
    it states. The cut names the last fact each partition had committed when
    the cut began, and the state is read at the quiet point that follows it,
    with no lock of this run held: the coordinator drains the pipeline — no
    commit and no state application in flight — and asks every holder for its
    account there. A fact that lands while the cut waits for the drain is at
    worst caught up twice by the restore — its slice entry and its replay both
    apply — and never one the restore skips, because every replay path applies a
    fact by its identity.

      - The run-level cut is this management face and the close of the
        run (see fileClosingCheckpoint), and no commit states it: the
        automatic checkpoint of a session chain is that chain's own cut (see
        requestSessionCheckpoint), so a chain that keeps committing widens no
        account of the run.

    The redline list (3 rules): MUST read the watermark before the state,
    so the cut never states a position past the state it carries. MUST read
    the holders' state with no lock of this run held, so a holder that commits
    under its own lock never waits on the cut asking it for that state.
    MUST refuse the whole checkpoint when one slice refuses to state itself,
    rather than restore that consumer beside an empty state. MUST NOT file a
    checkpoint the run cannot name an owner for: a fact naming no owner never
    reaches the storage tier.

func (r *Run) CheckpointFiled() (event.EventID, event.CheckpointOffset)
    CheckpointFiled reports the identity of the newest checkpoint this run filed
    and the cut it states, so a caller reads the coverage of the checkpoint it
    holds.

func (r *Run) CheckpointSession(ctx context.Context, addr event.Address) (event.EventID, bool, error)
    CheckpointSession takes one cut of the named session chain and files the
    fact it states. The cut names the last fact each partition had committed
    when the cut began — the same watermark the framework's own cut names,
    so a session checkpoint and a framework checkpoint are read back on one
    axis — while the state is the state of that chain alone: the cut drains the
    commits of the chain, asks every holder what it states about the session,
    and files a checkpoint whose slices are that session's.

      - The checkpoint is filed under the session's own address under the
        content identity of the state it states, so the index answers which
        chain a checkpoint belongs to without reading its body and without the
        checkpoint entering that chain's projection.
      - A commit of another chain that lands beside the cut is past its
        watermark and is replayed by the boot, so the cut pays nothing for it
        and never waits on it.

    The redline list (3 rules): MUST read the watermark before the state, so
    the cut never states a position past the state it carries. MUST drain only
    the named chain, so a cut of one session waits for no commit of another.
    MUST state nothing about a holder that keeps no state of a session, rather
    than copy another chain's account into this checkpoint.

func (r *Run) Close(ctx context.Context, req agent.CloseRequest) (report agent.DrainReport, closeErr error)
    Close closes the runtime's own side for the named session address: the
    request is judged first, new input is refused next, the run quiesces to its
    fixed point, and only then does the session side close. The close reports
    one of three states: a run at rest, a run that spent its budget with work
    still on the chain, or a run it could not judge. The session side closes
    after the quiesce, so the mailbox bookkeeping an in-flight tool result still
    lands through stays open exactly as long as the quiesce may need it.

    The one absolute budget of the request covers every join and teardown the
    close takes: the resident consumption loops are marked first — without
    cancelling anything they fly, so the obligations they hold are finished
    for real inside the budget or stay named on the chain — and joined under
    the same deadline, so a close beside a producer that never stops answers
    Cut beside that producer's name instead of waiting on it without an end.
    A repeated close retries the quiesce the same way until the run reaches
    rest. The storage tier the run opened ends exactly when the process holds
    no further commit to that root: a resident consumption loop the close left
    inside a model production, and a writer that has not confirmed its stop,
    are the two sources a commit after this return could come from, so the root
    goes to a next writer when neither stands and is kept when either does,
    whatever state the report names. An obligation left standing on the chain —
    an input no answer closed, a notice no turn consumed — is state a restart
    reads and not a commit this process owes, so a cut beside those alone gives
    the root up; a cut beside work still in flight keeps its write rights, and
    the refusal a released worker owes a closed session lands through the view
    the run holds. The kernel drops the lock when the process exits, so a root a
    close keeps is never a lock a later process inherits nor one anybody has to
    clear. A repeated close files no second checkpoint, because the first close
    filed the one it owed through the view it held and that view ends with it.
    The redline list (7 rules): MUST judge the timeout of the close before any
    side effect it would take, so a close naming none is refused with the run
    untouched. MUST refuse new input before the first quiesce of the close.
    MUST mark the resident consumption loops the loop mounted for itself before
    the first read of the rest criterion, and join them inside the budget the
    request named, so a segment those loops still fly is waited out or named
    — never unbounded before Cut and never cancelled by the close itself.
    MUST judge the run by the one rest criterion, never by an emptied queue
    or an elapsed wait. MUST NOT report a run at rest while a writer has not
    stopped. MUST release the storage tier by the commit sources that stand
    at the release, never by the state the report names. MUST read the writer
    ledger again at the release it takes, so a production that began after the
    criterion keeps the root it would commit through.

func (r *Run) CloseMCPServers() error
    CloseMCPServers releases every MCP server the live registry holds: the close
    closes each server's connection exactly once, waits for the calls still in
    flight and answers the release errors it accumulated. An embedding process
    calls it beside the close of the run; a repeated call releases nothing anew.

func (r *Run) CommitHistory(addr event.Address, msgs []model.Message)
    CommitHistory is the write side of the same one face: the transcript one
    ended drive accumulated is already carried by the mapped sequence of the
    session — every fact of the range entered it as it committed, in commit
    order, with the boundary the next request presents — so committing it here
    keeps no second copy and appends nothing.

    The call is kept as the seam the loop commits an ended drive's transcript
    through: a loop beside this face needs no branch of its own, and a run
    beside no mapped sequence records no transcript at all, exactly as a chain
    whose facts committed nothing has nothing to present. The history a restart
    reads comes back from the durable fact chain by replay, never from this
    seam.

func (r *Run) CommitToSession(ctx context.Context, addr event.Address, evt event.Event) (event.EventID, error)
    CommitToSession commits one event into the fact chain of an explicit
    address, under a fresh invocation identity when the caller states none,
    and runs the target agent's own published pipeline over the fact exactly as
    any other commit of this run: an address the run cannot establish is refused
    by name.

    The commit is a write of this run, never a second store beside it: the fact
    lands in the same live ledger, on the same durable log and in the same
    mapped sequence as the target session's own input, so that session's next
    assembly reads it like any other external input. The address block of the
    event is backfilled, never overwritten: a source, target or owner the caller
    already stamped is kept as the caller wrote it, and only an unstated stamp
    reads as the target address of the commit. The purposes it serves are these:

    - a task notification's material: the notice lands as the user message its
    address pulls, so the attention projection reads it as input rather than
    as a line beside it - the audit facts of the host: an execution state,
    a refused delivery and a delivered failure notice each land as one
    feedback fact that carries no model payload - the shared write seam of
    the full-duplex face: a send from one session to another and a reflection
    delivery both land their body through the commit-only segment below, which
    backfills the address block by this face's rule and leaves the observation
    to the target's own next boundary

func (r *Run) CommittedEvent(ctx context.Context, id event.EventID) (event.Event, error)
    CommittedEvent reports the fact an identity names: the live fact of this
    process when it holds one, and otherwise the event the storage tier already
    committed. A committed body carries every field the event committed with,
    so a fact restored from the tier carries the whole metadata projection, the
    native payload and the lineage its bytes carry and never an invented one.

func (r *Run) CommittedFacts() int
    CommittedFacts reports how many facts this run holds: the counter the
    metrics endpoint reports beside the turns and deliveries of the host.

    The control-plane records of the configuration chain are not part of it:
    a generation retirement is filed under the configuration change type with
    the frozen generation key and names no session chain, so it is held and
    readable by identity while it never stands for a fact of the material this
    run carries.

func (r *Run) DeliveryLedger() *DeliveryLedger
    DeliveryLedger reports the delivery ledger of this run, or nil beside no
    run.

func (r *Run) Diagnostics(ctx context.Context, filter query.ListFilter, switches DiagnosticSwitches) (DiagnosticReport, error)
    Diagnostics reads every diagnostic face of this run under the caller's
    authorization scope: the unified runtime map beside the reflection,
    training, observation and lifecycle readings, each taken from the owner that
    already holds it. The read moves nothing and keeps no copy, so two reads of
    one unchanged scene answer the same report and a later admission shows up in
    the next read.

    The unified map carries no switch and stays readable while every optional
    face is closed. A face the assembly carries no wiring for names that state
    in its reason instead of failing the whole read.

func (r *Run) DurableFactReader() rl.FactReader
    DurableFactReader returns the read-only export face over this run's durable
    session chains. EachSessionFact enumerates the identities and reads their
    bodies by identity, so archived facts use the same locator as hot facts and
    a failed read is returned rather than hidden behind a partial chain.

func (r *Run) EachSessionFact(ctx context.Context, addr event.Address, visit func(event.Event) error) error
    EachSessionFact streams the durable chain of one session in commit order:
    the cold-start read of a chain, which names every fact the session committed
    beside the window the live ledger still presents. The store seat and index
    entries name hot and moved identities; each body used below is read through
    GetEvent and decoded the way CommittedEvent decodes one identity. The order
    is the global commit rank the landing path assigned, which a replay refolds
    at the boundaries the commits recorded. A run beside no storage tier holds
    no durable chain, so the visit answers the resident window alone in commit
    order. A visit error ends the stream and is returned.

    A framework checkpoint names the chain it states without entering it,
    so the stream leaves it out under either branch: the index answers which
    chain a checkpoint belongs to, while the state it carries is the boundary a
    boot starts from rather than material the chain committed. The commit path
    already holds that line by keeping a checkpoint out of the resident ledger,
    so a stream that read the stored checkpoint back would hand a reader — a
    projection rebuild above all — the state slices as transcript lines the run
    never committed.

func (r *Run) ExecState(key tagentexec.ResourceKey) (tagentexec.Explanation, error)
    ExecState reports the retained state of one execution resource the ledger
    of this run holds: the lease deadline, the renewals observed after the
    acquiring call returned and the stop the resource was last seen under.
    The read is the diagnostic face of the same ledger the exec face acquires
    through, so it moves nothing; a run assembled beside no ledger refuses the
    read by name instead of answering an empty state.

func (r *Run) GenerationConsumers(gen state.Generation) []GenerationConsumer
    GenerationConsumers reports the consumers the generation-scoped registry
    rebuilds, in build order: the name each registration is keyed by beside
    the exclusive registration the served generation carries for it.
    The read is the diagnostic face of the registry the publication path drives,
    so it moves nothing; it names a generation other than the served one as the
    registrations that generation would take rather than the ones in service.

func (r *Run) InjectEvent(ctx context.Context, evt event.Event, invocationID event.InvocationID) (agent.Turn, event.EventID, error)
    InjectEvent commits one explicit input event and wakes its address Consumer,
    exactly as Invoke does. The input keeps its source invocation, while the
    Consumer mints the segment identity that answers it. The caller owns the
    event's address and lineage; this entry backfills only the stamps the caller
    left unstated — an unstated source and target read as the owner of the
    event, an unstated invocation identity as the one this call names — while
    the runtime instance stamp is always this run's own and never the caller's
    to write. The fact commits under the identity the event carries after the
    backfill, and the drive runs the range under that same identity.

func (r *Run) Invoke(ctx context.Context, req InvokeRequest) (agent.Turn, error)

    Invoke drives one invocation through the persistent event loop: the input
    is aggregated into the range's own transcript, every decision borrows
    the binding generation effective at its own start, and the settled tool
    notifications backflow to this invocation to drive its next decision. The
    turn reports the decisions it ran and the terminal the latest one reduced
    to. One address Consumer may batch inputs while preserving each source
    invocation; Run.Invoke waits for the segment that actually consumed its own
    input facts.

    The composition root establishes the session site of the explicit address on
    this instance and grants the diagnostic read face of the run a read of it,
    so the site is owned and read back from the state owner rather than mirrored
    beside it. Every input message commits as an entry fact of the range before
    the drive begins, so the turn-start boundary is one committed fact the
    observation reads back. The redline list (3 rules): MUST aggregate the
    input into the range's own transcript and never batch two invocations of one
    session. MUST borrow the binding generation effective at each decision's own
    start. MUST NOT let an admission receipt stand for the result of the call.

func (r *Run) LeaseLosses() []error
    LeaseLosses reports the model configuration changes whose fact could not
    commit, as a copy the caller owns: a judgment that reached no ledger is
    named here rather than read as a move that happened.

func (r *Run) LeasePublications() []rl.ModelIdentity
    LeasePublications reports the versions the model leases installed through
    this run's default publication entry, in installation order, as a copy the
    caller owns.

func (r *Run) ModelInFlight(addr event.Address, instance event.InstanceID) (event.InvocationID, event.DecisionID, bool)
    ModelInFlight reports the model request one site is executing, read off the
    consumption loop of this run: the range the decision serves and the identity
    of the decision itself. A site in another instance, a run beside no loop and
    a site running no request each answer no flight.

func (r *Run) NarrowFace(ctx context.Context, agent event.AgentID, selection state.VisibleSelection) error
    NarrowFace narrows the face one agent may see from the next request boundary
    on, or opens it again when the selection carries no list: the binding is not
    republished, so the change reaches the very next request. The host and the
    plugins that guard one agent call this; the request's tools, the environment
    block and the capture view all read the narrowed face.

func (r *Run) ObservationFacts() meditation.ObservedFacts
    ObservationFacts returns the read-only fact-chain face the scheduled
    reflection of this run judges on: the committed fact chain the run reads,
    carrying the lineage each fact was committed under.

func (r *Run) ObservedEvents(ctx context.Context, opts memory.QueryOptions) ([]memory.EventReference, error)
    ObservedEvents answers one query over the durable fact chain, independent
    of the runtime window and of any landing pass. A run assembled beside no
    storage tier refuses the read by name.

func (r *Run) Presentations() []view.Presentation
    Presentations reports the After pass presentations this run handed to
    its diagnostic read face, in the order those passes ran — each only
    after the canonical commit of its own fact — as a copy the caller owns.
    The presentations are read-out material beside the committed facts; reading
    them moves nothing.

func (r *Run) Progress() <-chan struct{}
    Progress reports the channel a close waits on: one pulse per movement of the
    account, merged so a close never misses the movement it has not read yet.

func (r *Run) Publish(ctx context.Context, decl *config.Declaration, agents map[event.AgentID]NativeAgent) (state.PublishOutcome, error)
    Publish runs one declaration's candidate binding through the sole
    publication entry and reports how the attempt took effect. The candidate
    records the baseline of the entry at construction and carries the canonical
    fingerprint of the declaration, so a byte-identical reload publishes nothing
    while a changed declaration takes effect as the generation a request that
    begins executing afterwards borrows.

    The configuration and lease dimensions of the diagnostic read take the
    account the publication just admitted, so the read source follows the owner
    of the live scene instead of a static copy or an empty ledger.

func (r *Run) Query(ctx context.Context, filter query.ListFilter) (query.Snapshot, error)

    Query serves one bounded, immutable reading of the live scene through the
    read-only projection, filtered by the authorization scope the caller already
    holds.

    The reading grants no authorization of its own and derives every count from
    the detail entries it returns: an object outside the presented scope is
    excluded rather than rewritten, and a source that cannot be read is refused
    by name instead of being answered as empty detail.

func (r *Run) RecallReads() recall.Reads
    RecallReads returns the recall read faces this run wires beside the
    retrieval face Run.Recall serves: the durable query and parent reader,
    the scoped original store of that tier and the embedding binding of this
    assembly. A run assembled beside no storage tier wires no table and no
    original store, and a run beside no embedder wires no embedding, so a caller
    binds exactly the faces that answer and leaves the rest as the named refusal
    the recall surface already states.

func (r *Run) RecordingLosses() []agent.RecordingLoss
    RecordingLosses reports the training records the production points of this
    assembly could not write, in arrival order, each beside the record identity
    and the named failure that stopped the write. The account is the explicit
    gap ledger of the run: nothing the recorder refused is silently forgotten.

func (r *Run) Recovery() task.RestoreReport
    Recovery reports how the assembly folded the durable chains its storage
    already held at startup: one outcome per task the fold covered, which is
    the open work of the cut beside the chains the storage committed past it.
    A task that finished before the cut states no outcome here — the checkpoint
    that cut carries names none of them, so the boot never enumerated them
    — and the whole history behind the report is the read a caller asks for
    through the task account's own enumeration, which is linear in that history.
    The report is empty for an assembly beside no storage.

func (r *Run) ReflectionGate() meditation.WatermarkGate
    ReflectionGate reports the watermark gate of the generation in effect:
    the anchor store the reflection loop it mounted reads its consumed watermark
    from, and the store the assembly holds beside a generation that enables
    no meditation. It answers nil only beside an assembly wired with no anchor
    record at all.

func (r *Run) ReflectionInput() meditation.ReflectionInput
    ReflectionInput returns the injection face the scheduled reflection of this
    run drives its own loop session through: it commits the reflection input
    as a fact of the observing agent's own partition, drives that agent's loop
    session with it and reports what became of the turn.

func (r *Run) RegisterStateSlice(holder state.Stateful) (func() error, error)
    RegisterStateSlice mounts one consumer's recoverable state on the state seam
    and answers the disposer that unmounts it, which refuses by name while the
    slice still declares unfinished work.

func (r *Run) Rejections() []state.Rejection
    Rejections reports the feedback fact of every notification a target refused,
    as the state account of this run holds it: the notification each refusal
    answers beside the routing it was offered to and the reason the target gave.
    A refusal is a consumption result and never an obligation the criterion
    waits on, so the read is the diagnostic face of what the account already
    answered.

func (r *Run) ReplayEntries(session event.SessionID) ([]replay.ProjectionEntry, bool)
    ReplayEntries reports the projection entries one session chain registered
    for replay, in canonical form, and whether the session registered one
    at all. The read is the diagnostic face of the mapped sequence: the fold
    products a commit-driven fold minted are entries of this projection, so this
    is how a caller reads the sequence the request boundary presents without
    driving a request.

func (r *Run) RequestSnapshots() []RequestSnapshotRecord
    RequestSnapshots reports the safe request snapshots this assembly fixed
    before its model calls, in call order, as a structural-layer copy the
    caller owns: each Message, VisibleTools and VisibleSkills slice is copied,
    while nested ContentParts share the underlying parts of the fixed snapshot.
    Writing a shared part would be a caller bug; the snapshots themselves were
    fixed before the call. The snapshots are read back from the capture that
    fixed them — their one home — and a run assembled beside no capture answers
    none. Reading them moves nothing.

func (r *Run) SessionFacts(addr event.Address) []event.Event
    SessionFacts reports the facts of one session in the order they committed:
    the chain one address wrote, as the run holds it — the facts this process
    committed beside every fact the storage tier already held at assembly,
    both read through the one ledger. A fact outside the session the address
    names is answered never.

func (r *Run) SessionHistory(addr event.Address) []model.Message
    SessionHistory reports the transcript the named session accumulated across
    the drives that already ended on it, as a copy the caller owns.

    The history of one session chain is one face: the mapped sequence its
    commits record, read through the request boundary of the next invocation.
    This face carries no second copy of it, so it answers an empty transcript
    for every chain — a session whose material exists reads it from that
    sequence, and a session whose commits recorded none has none to read.
    A reader that keeps a transcript beside the sequence would present the same
    facts twice, once from the sequence and once from the copy, and a restart
    would present a different history than the live process, because the copy is
    not a durability record while the sequence is replayed from the durable fact
    chain.

func (r *Run) SessionPresented(addr event.Address) map[event.EventID]bool
    SessionPresented reports the facts of one session chain whose own text
    the request prefix of that session presents: the entries the registered
    projection still holds ahead of the boundary its ended material reaches,
    kept to the ones the assembly presents at their own text rather than at the
    ticket, the summary or the product a tight budget or a fold leaves in their
    place.

    The resident consumption loop judges the material of a pull by this read,
    so the request prefix and the segment transcript present one fact between
    them exactly once: a fact the prefix carries is left out of the transcript,
    and a fact the prefix carries nowhere — behind the boundary, or consumed
    by a fold before any decision read it — is carried by the segment that
    drives it. The read is the assembly the request itself runs, never a second
    judgment of the same material. A session this run registered no sequence
    for answers nothing, because no prefix is assembled for it and no fact is
    presented there.

func (r *Run) SessionRetention(ctx context.Context, addr event.Address) (SessionRetention, error)
    SessionRetention reports the effective event set of one agent session chain,
    which is what the retention of that chain keeps in its active log. The set
    is read from the chain's own material beside the index the storage files:
    the walk states the facts the chain committed at or past its newest
    checkpoint — the increment the cut does not cover yet — and the material
    adds the facts its consumers still read back, so the set is exact on both
    sides and needs no guess about which event is old.

      - The walk reads index entries newest first and stops at the chain's own
        cut, so it costs the increment of this chain beside the entries other
        chains committed since that cut, and no body of the history behind it.
      - The index states the partition beside the session, so the two agents
        of one session id each answer the set of their own chain and never the
        other's.
      - A storage that holds no cut of the chain answers a set that keeps
        everything: with no state stated past any fact, nothing can be spared,
        and an entry that landed without its index being readable keeps the log
        whole rather than moving material a reader may still need.

func (r *Run) SessionToolNames(agent event.AgentID, session event.SessionID) ([]string, error)
    SessionToolNames reports the tool names one session's request face exposes,
    in the order the request emits them. It reads the live, session-scoped tool
    face of the agent's current binding — reflection-only tools appear only for
    the agent's dedicated reflection session — so a caller observes exactly the
    face a request at that session would carry, without driving a turn.

func (r *Run) StateRegistry() *state.StateRegistry
    StateRegistry reports the state seam of this run: the registry a consumer
    mounts its recoverable state on.

func (r *Run) Unsettled(ctx context.Context) task.Unsettled
    Unsettled reports the rest criterion of this run: the work it accepted
    and has not finished beside the notifications no consumption confirmed.
    The close, the restart and the report read it and no other, so the task
    chain and the consumption ledger are judged once.

type SessionFolds interface {
	// SessionOf reports the agent session chain one committed fact belongs to.
	SessionOf(ctx context.Context, id event.EventID) (event.Address, bool)
	// ProjectionOf reports the projection one chain registered for replay beside
	// the window it was registered under.
	ProjectionOf(ctx context.Context, addr event.Address) (*replay.ReplayProjection, FoldWindow, bool)
	// RequestCheckpoint asks for a checkpoint of one chain. The request is a
	// signal: the filer takes the cut at a quiet point, and the caller never waits
	// for the cut it asked for.
	RequestCheckpoint(ctx context.Context, addr event.Address)
	// FileCompressRequest files one compression judgment the fold answered on the
	// chain of the address whose material was judged, beside the window the
	// judgment was made under.
	FileCompressRequest(ctx context.Context, addr event.Address, request event.CompressRequest, window FoldWindow) error
}
    SessionFolds is the age fold's address face: it resolves a fact's chain,
    projection, window, checkpoint request and compression judgment filing.
    The composition root implements it over the live ledger and replay registry,
    and the full agent+session address keeps shared session ids isolated.

    红线清单（3 条）： MUST answer a fact no session chain owns as unowned. MUST answer
    the projection and the window the session registered, never one the plugin
    invents. MUST NOT fold a session whose registered window names no positive
    token window.

type SessionRetention struct {
	// Has unexported fields.
}
    SessionRetention is the effective event set of one agent session chain:
    the committed facts a restart of the chain still reads back, the checkpoint
    that states the material those facts belong to, and every fact the chain
    committed at or past that checkpoint. The set is what the active log of the
    chain keeps; an event outside it is one the chain already folded into the
    state the checkpoint states, so the chain reads it back from its history and
    never replays it from the log it keeps.

    Nothing here guesses. The read dependencies are the ones the holders state
    beside their material (never a payload read, never a judgment about how
    old a fact is, never an inference from an unfinished task), the checkpoint
    is the newest one the chain filed, and the facts at or past it are the
    increment that checkpoint does not cover yet. A chain the storage holds no
    checkpoint of keeps its whole log, because no state has been stated past
    which a fact could be spared; a chain whose material names no dependency
    keeps the checkpoint and its increment alone, rather than the whole history
    behind it.

func (s SessionRetention) Retains(key event.EventID) bool
    Retains reports whether one committed fact of the chain stands in the
    effective event set. The answer is for the facts of the chain the set
    belongs to: a chain the storage holds no checkpoint of retains every fact of
    its log.

type SettleDriver struct {
	// Has unexported fields.
}
    SettleDriver is the fact->observation face of the one turn a terminal notice
    fires at the address its routing froze. An observation wakes the pump,
    and the pump reads the mailbox account: every entry there is claimed, driven
    beside the committed fact its notification points at, and consumed on that
    same account once the turn returned. The driver keeps no queue of its own,
    so nothing it holds can be lost by a stop or a restart.

func NewSettleDriver(
	lookup func(context.Context, event.EventID) (event.Event, error),
	wake func() SettleWake,
	fire func(context.Context, event.Address, event.Event) error,
	opts ...settleDriverOption,
) *SettleDriver
    NewSettleDriver assembles the settle face over the fact lookup of one run,
    the mailbox account of that run and the follow-up drive of its host.
    The pump starts beside the driver and rests until a wake or an observation
    asks it to read the account.

func (d *SettleDriver) DeclareScope(declaring string, targets ...string)
    DeclareScope declares the dispatch white list of this driver: the party
    the declaration belongs to and the target agent names it froze. The table
    starts absent, so a driver that never declares one refuses every dispatch;
    a declaration that names no target refuses every dispatch too, exactly as an
    empty deliver_to table does on the send face.

    The face is read by the pump, so the write takes the driver's own lock.

func (d *SettleDriver) DrivesObligation()
    DrivesObligation marks this face's duty: the observation wakes the pump,
    and the work it woke is owed on the mailbox account, so a failed observation
    leaves the follow-up turn owed and the account hands it to the next
    decision.

func (d *SettleDriver) Material() plugin.Material
    Material declares what this driver reads, when it reads it and what a failed
    reading leaves behind: one committed fact read after its commit, where a
    failed observation keeps the follow-up turn owed on the mailbox account.

func (d *SettleDriver) Name() string
    Name reports the stable name of this plugin instance.

func (d *SettleDriver) ObserveCommit(ctx context.Context, id event.EventID) error
    ObserveCommit reads the fact one commit wrote and wakes the pump when the
    fact is one the settle trigger table fires on. The observation itself starts
    nothing: the mailbox is the one account that answers whether work waits,
    so a repeated observation of one delivered notification claims no second
    turn — the entry is either consumed already or claimed by the turn it
    started. A fact that is not a terminal delivery fact is ignored in silence:
    those are not settles nobody drives, they are settles somebody already read.
    A failed read is reported back and never rolls the committed fact back.

func (d *SettleDriver) Port() plugin.Port
    Port reports the consumption this driver serves: one committed fact in, one
    observation out. The observation is the follow-up turn the fact may fire.

func (d *SettleDriver) Stop()
    Stop ends the driver: no further commit wakes the pump, the turn in flight
    is cancelled, and Stop waits for the pump to return. What the mailbox
    still holds is kept as it stands — an unconsumed notice outlives the stop,
    so the next process resumes the turn it owes. A repeated stop is a no-op.

func (d *SettleDriver) Wake()
    Wake asks the pump to read the mailbox account again. The boot calls it once
    the restored account is in place, and any number of wakes collapse into the
    work the account already carries: a wake starts no turn of its own.

type SettleWake interface {
	// Unconsumed reports every mailbox entry whose consumption has not
	// completed, in the one order the account answers in.
	Unconsumed() []state.WorkSeat
	// Claim takes one pending entry for this executor alone, so one
	// notification starts one turn however often it is observed.
	Claim(ctx context.Context, addr event.Address, instance event.InstanceID, seq state.AcceptSeq) error
	// Release hands one claimed entry back to the pending pool, so an executor
	// that stopped beside a claim keeps the work owed instead of holding it.
	Release(ctx context.Context, addr event.Address, instance event.InstanceID, seq state.AcceptSeq) error
	// Consume records the completed consumption of one claimed entry, on the
	// same account the claim was taken from.
	Consume(ctx context.Context, addr event.Address, instance event.InstanceID, seq state.AcceptSeq) error
}
    SettleWake is the mailbox account the settle pump drives its turns from:
    one face that answers whether work waits and moves one entry through claim,
    release and consumption on the same ledger. The state store behind one run
    satisfies it.

    The redline list (4 rules): MUST start exactly one follow-up turn per
    claimed entry and close it beside its consumption receipt. MUST close an
    entry whose recorded attempt already landed its terminal with that turn's
    receipt and drive no second turn. MUST NOT replay an entry whose consumption
    receipt is already recorded. MUST NOT hold a claimed entry beside a turn
    that stopped before its delivery.
