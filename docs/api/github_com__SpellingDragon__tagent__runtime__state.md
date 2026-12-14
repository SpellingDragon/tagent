package state // import "github.com/SpellingDragon/tagent/runtime/state"

The state seam of a runtime: a consumer that holds recoverable state delegates
the state to the framework here, and the framework aggregates every registered
slice into one checkpoint cut and restores them from one. The consumer never
owns a recovery read path of its own, because a bespoke reader grows with the
history it reads while a checkpoint slice stays the size of the state it states.
Registration is an effect: the returned disposer is the only way a slice leaves
the registry.

The failure cause chain of the two reload paths: a structural change that is
refused or fails keeps the chain of the causes it rests on — the source file,
the normalized line within it and the named reason beside it — so the failure is
locatable and is never swallowed into a generic reload failure.

Each link wraps the failure it reports, so the chain stays matchable by
errors.Is and errors.As all the way down: the source and the line locate the
change, the reason names what stopped it, and the wrapped failure keeps the
named refusal underneath.

The FILE lazy-read face of the effective binding: the state owner holds the
structural binding of a prompt — which files, in which order — while the file
content is read here at the request boundary and fixed as the version that one
request uses.

- The two are never conflated: the structural binding belongs to the published
generation, the content version does not. - A file change takes effect at the
next request boundary at once — no register, no evaluation and no precondition
gate stands in its way — and it never assigns a structural generation. - A
request under way keeps the content it fixed and is never half-way spliced with
a newer file. - Skill content is read through the framework skill repository
(the RefreshableRepository rescan that replaces the whole index and the parser
behind it); this face is only the request-boundary glue around it, with no skill
scanner and no parsing copied here.

The generation-scoped consumer registry of one assembly: a Boot-once consumer
registers the builder of its per-generation instance here, and the publication
path drives the registry without naming any consumer. The registry owns
construction order and the fail-closed release of a candidate that stops part
way; the whole-generation switch, the borrow drain and the retirement release
stay with the publication entry and its ledger.

The mailbox state slice: the notifications the mailbox still owes a delivery
for, as the framework checkpoint carries them. The slice is the size of the work
still owed, never of the work the process already delivered, so a boot restores
the obligations a stopped run left open instead of replaying the history that
produced them.

Package state is the runtime's state owner: it establishes the agent and session
sites an explicit address names, admits a prepared plan as the next effective
binding generation, closes a session's own side, and accepts the notifications a
task intends to deliver.

The package holds the effective bindings and the session sites, and an executor
borrows a binding for one request rather than keeping a second writable source
of its own. The store, the borrowing face, the send seam and the durable commit
are the behaviour behind the ports.

CONSTANTS

const GenLeaseKind = "gen"
    GenLeaseKind names the resource kind of a generation-scoped consumer's
    exclusive registration.

const StateSliceMailbox = "mailbox"
    StateSliceMailbox is the name the mailbox slice is keyed by in a checkpoint.

VARIABLES

var (
	// ErrPlanMissing reports a StatePlan construction whose declaration plan
	// carries no declaration, so no agent list names the candidates.
	ErrPlanMissing = errors.New("state: the declaration plan carries no declaration")
	// ErrAgentBindingMissing reports a declared agent no candidate binding was
	// constructed for.
	ErrAgentBindingMissing = errors.New("state: no candidate binding was constructed for the declared agent")
	// ErrAgentBindingUnexpected reports a candidate binding for an agent the
	// declaration does not name.
	ErrAgentBindingUnexpected = errors.New("state: candidate binding names an agent the declaration does not")
	// ErrBindingIncomplete reports a candidate binding that carries no model, so
	// no request could ever execute on it.
	ErrBindingIncomplete = errors.New("state: the candidate binding carries no model")
	// ErrPlanEmpty reports a plan that carries no agent binding to hold.
	ErrPlanEmpty = errors.New("state: the candidate plan carries no agent binding")
	// ErrAgentUnknown reports a borrow of an agent no held binding serves.
	ErrAgentUnknown = errors.New("state: no binding is held for the named agent")
	// ErrHandleReleased reports the release of a binding handle already released.
	ErrHandleReleased = errors.New("state: the binding handle is already released")
	// ErrBindingRefUnknown reports a derived borrow through a binding reference
	// that names no borrow this holder issued: the zero reference, a reference
	// issued by another holder, or one carried over from a previous run.
	ErrBindingRefUnknown = errors.New("state: the binding reference names no borrow this holder issued")
	// ErrBindingGenerationReleased reports a derived borrow through a binding
	// reference whose initiating generation has already been released. The
	// named binding is gone, and the current generation is never lent in its
	// place. It is a named case of ErrBindingRefUnknown, so a caller matching
	// the refusal of any reference that resolves here matches it too.
	ErrBindingGenerationReleased = fmt.Errorf("%w: the generation it names is already released", ErrBindingRefUnknown)
)
var (
	// ErrFileRootMissing reports a prompt file read through a file source that
	// names no root to read it under.
	ErrFileRootMissing = errors.New("state: the file source names no root")
	// ErrSkillRepositoryMissing reports a skill file read through a file source
	// that carries no skill repository to read it through.
	ErrSkillRepositoryMissing = errors.New("state: the file source carries no skill repository")
	// ErrFileKindUnknown reports a file reference whose kind is neither prompt
	// nor skill, so no read path belongs to it.
	ErrFileKindUnknown = errors.New("state: the file reference names no known kind")
)
var (
	// ErrDeliveryNotAllowed reports a notification whose task carries no
	// delivery registration, so no target is named for it and the delivery is
	// refused instead of guessed.
	ErrDeliveryNotAllowed = errors.New("state: no delivery registration routes this notification")
	// ErrTaskIdentityMissing reports a delivery registration that carries no
	// task identity, so no notification could ever be routed by it.
	ErrTaskIdentityMissing = errors.New("state: delivery registration carries no task identity")
	// ErrNoticeIdentityMissing reports a notification that carries no task
	// identity, so no repeat of it could ever be recognized as the same
	// notification.
	ErrNoticeIdentityMissing = errors.New("state: notification carries no task identity")
	// ErrNoticeConflict reports a notification that reuses a recorded identity
	// with different content.
	ErrNoticeConflict = errors.New("state: notification identity carries different content")
	// ErrEntryUnknown reports a mailbox entry no acceptance sequence names.
	ErrEntryUnknown = errors.New("state: no mailbox entry at the named acceptance sequence")
	// ErrClaimConflict reports a claim of a mailbox entry another executor
	// already claimed.
	ErrClaimConflict = errors.New("state: the mailbox entry is already claimed")
	// ErrNotClaimed reports a consumption of a mailbox entry no executor has
	// claimed yet.
	ErrNotClaimed = errors.New("state: the mailbox entry is not claimed yet")
	// ErrClaimSettled reports the reclaiming or the repeated consumption of a
	// mailbox entry whose consumption has already completed: the receipt stands
	// as the settled record, and the repeat is refused by name instead of
	// answering the success the first consumption already recorded.
	ErrClaimSettled = errors.New("state: the mailbox entry is already consumed")
	// ErrDeliveryRefused reports a notification whose target refused the delivery
	// beside the site that owns it, so the notification is answered: the refusal
	// is the consumption result of that notification and the account keeps it as
	// the feedback fact it is rather than retrying the same delivery.
	ErrDeliveryRefused = errors.New("state: the target refused the delivery of the notification")
)
var (
	// ErrIncompleteAddress reports an address that does not name both an agent
	// and a session, so no site and no target can hang on it.
	ErrIncompleteAddress = errors.New("state: address does not name both an agent and a session")
	// ErrInstanceMissing reports a site operation that carries no instance
	// identity, so the instance that owns the site cannot be told apart from
	// another one.
	ErrInstanceMissing = errors.New("state: operation carries no instance identity")
	// ErrUnknownTarget reports a target no established site serves.
	ErrUnknownTarget = errors.New("state: no site serves the named target")
	// ErrSessionClosed reports input aimed at a site whose own side is closed
	// to new input.
	ErrSessionClosed = errors.New("state: the session side of the named site is closed")
	// ErrInstanceRetired reports input aimed at the site of an instance another
	// instance has replaced under the same address.
	ErrInstanceRetired = errors.New("state: the named instance is retired")
	// ErrPublishNotCarried reports a publication the memory store holds no
	// effective binding generation for.
	ErrPublishNotCarried = errors.New("state: publication is not carried by this store")
)
var (
	// ErrDecisionIdentityMissing reports an occupancy entry that carries no
	// invocation identity or no decision identity, so no decision slot could be
	// held for it.
	ErrDecisionIdentityMissing = errors.New("state: occupancy entry carries no decision identity")
	// ErrSlotHeld reports a session decision slot another invocation already
	// holds, so the second effective model decision is refused instead of
	// running beside the first.
	ErrSlotHeld = errors.New("state: the session decision slot is already held")
	// ErrSlotNotHeld reports a vacating of the session decision slot by an
	// invocation that does not hold it.
	ErrSlotNotHeld = errors.New("state: the named invocation holds no decision slot of the session")
)
var (
	// ErrRequiredCheckMissing reports a publication refused for missing required
	// evidence: a required check the governance left undispositioned. A check
	// without a disposition is a missing check and is never read as passing.
	ErrRequiredCheckMissing = errors.New("state: the publication carries no disposition for a required check")
	// ErrPublicationContractEmpty reports a publish contract that requires no
	// check at all. It is a named case of ErrRequiredCheckMissing: a contract
	// that demands no evidence refuses every publication.
	ErrPublicationContractEmpty = fmt.Errorf("%w: the publish contract requires no check", ErrRequiredCheckMissing)
	// ErrCheckRefused reports a publication one governance check refused.
	ErrCheckRefused = errors.New("state: a governance check refused the publication")
	// ErrExemptionUnrecorded reports a check exemption that carries no reason or
	// no scope. An exemption is recorded explicitly or it holds nothing.
	ErrExemptionUnrecorded = errors.New("state: the check exemption records no reason or no scope")
	// ErrPublicationCommitterMissing reports a publisher that carries no
	// publication recorder, so no publication record could be committed beside
	// any switch it would make.
	ErrPublicationCommitterMissing = errors.New("state: the publisher carries no publication recorder")
	// ErrBindingHolderMissing reports a publisher that carries no binding holder.
	ErrBindingHolderMissing = errors.New("state: the publisher carries no binding holder")
	// ErrGenerationDiverged reports a hold that assigned a generation other than
	// the one the committed publication record names: a publication outside this
	// entry touched the holder and the numbering it owns.
	ErrGenerationDiverged = errors.New("state: the assigned generation diverges from the committed publication record")
	// ErrRollbackUnavailable reports a rollback with no previous full
	// configuration to rebuild from: no publication has superseded another yet.
	ErrRollbackUnavailable = errors.New("state: no previous full configuration is available to roll back to")
	// ErrRollbackSourceMismatch reports a rollback candidate that carries
	// content other than the rollback source it rebuilds.
	ErrRollbackSourceMismatch = errors.New("state: the rollback candidate does not carry the rollback source fingerprint")
)
var (
	// ErrSkillReadMissing reports a skill load fixed through no read: the load
	// carries no way to read the skill body it is asked to fix.
	ErrSkillReadMissing = errors.New("state: the skill load carries no read")
	// ErrToolSetClosed reports a tool registration on tool resources whose
	// tool sets were already closed.
	ErrToolSetClosed = errors.New("state: the tool resources are already closed")
)

    ErrSkillReadMissing and ErrToolSetClosed are the named failures of the
    tool-resource face of the effective binding: the registration records of the
    native tools the composition root registered — which tool, of which native
    family, read from which source — beside the skill load state those tools
    leave in the state owner.

    - A skill load is a state fact of the binding generation the request
    borrowed, so it is recorded on the tool-set connection that binding carries
    and read back from it. - The body and the content version are fixed at one
    request boundary and kept as that request's fixed view: a file rewritten
    while a request is under way is never spliced into it, and the next request
    boundary reads the rewritten content anew.

var ErrBaselineAdvanced = errors.New("state: the candidate baseline was advanced by a newer publication")

    ErrBaselineAdvanced reports a candidate discarded at the commit point: the
    baseline it recorded at construction was advanced by a newer publication,
    so the candidate is stale and never overwrites the newer publication.

var ErrNoticeNotOwed = errors.New("state: the notification carries no delivery obligation")
    ErrNoticeNotOwed reports an acceptance of a notification the commit holds no
    delivery obligation for, so there is no delivery state to advance.

var ErrReadNotAllowed = errors.New("state: read is not allowed for this subject and target")
    ErrReadNotAllowed reports a read of a target no grant covers for the subject
    that asked. An authority that holds no grants refuses every read.

var ErrSeatRefused = errors.New("state: the task checkpoint states an account this commit cannot hold")
    ErrSeatRefused reports a checkpoint whose task entry cannot state the
    account of a commit: an entry of no identity, a receipt filed under another
    task than the one it answers, or a record of another task than the entry
    names. The boot refuses such a checkpoint by name instead of seating an
    account it would answer with a silently dropped receipt.

var ErrSpecConflict = errors.New("state: the task's admission material is already declared with other content")
    ErrSpecConflict reports a declaration that would replace the admission
    material of a task with other content than the material already stored.

var ErrSpecSourceMissing = errors.New("state: the task's admission material names no complete source session")
    ErrSpecSourceMissing reports a declaration whose Spec.Source names no
    complete (agent, session) address: the task manager slices a task by the
    session its admission names, so a declaration stating none owns no slice
    and is refused by name instead of guessed into the framework range or the
    session of the caller.

FUNCTIONS

func GenLeaseKey(gen Generation, consumer string) string
    GenLeaseKey names the candidate-exclusive registration of one
    generation-scoped consumer: the generation the candidate publishes beside
    the consumer's registered name, in the frozen form "gen:<id>:<consumer>".

func NewStatePlan(plan OrgPlan, agents map[event.AgentID]AgentBinding, leases []LeaseRef) (StatePlan, error)
    NewStatePlan instantiates the candidate StatePlan of one configuration
    change: the Agents map is keyed by the identity of every declared agent,
    and the candidate resource registrations stay in the order the candidates
    were constructed. A declared agent no candidate binding was constructed for,
    a binding for an agent the declaration does not name, and a binding that
    carries no model each refuse the plan by name.

func ToolFace(binding AgentBinding, session ...event.SessionID) (map[string]trpctool.Tool, []string)
    ToolFace reports the native tools one binding's request carries beside
    the order their definitions are emitted in: the tools published with the
    binding in name order first, then the tools registered on its resources
    after the binding was published, in registration order. Both the request's
    tool map and the environment block's tool list read this one face, so a
    model never reads a tool name it cannot call. Keeping the later-registered
    tools behind the published ones also keeps the provider-side prefix cache
    valid for the larger stable part of the request. - A named session reads
    the session-scoped face: reflection-only tools are dropped for every session
    other than the binding's dedicated reflection session; a call that names no
    session reads the full published face.

TYPES

type AcceptSeq uint64
    AcceptSeq is the monotonic acceptance sequence of one accepted input. It is
    assigned at acceptance, and a later claim or consumption never rewrites it.

type AgentBinding struct {
	// Model is the native model the agent runs against.
	Model model.Model
	// Tools lists the native tools visible to the agent.
	Tools []trpctool.Tool
	// Plugins is the ordered plugin pipeline of the agent; the order is the
	// published order and is never reassembled mid-request.
	Plugins []plugin.Instance
	// PromptSource is the prompt source of the agent.
	PromptSource PromptSource
	// Set is the tool-set connection of the agent; its Close is governed by a
	// resource lease rather than by the release of this binding.
	Set trpctool.ToolSet

	// Has unexported fields.
}
    AgentBinding is the live binding of one agent: the native model, tools and
    ordered plugin pipeline a request executes with, together with the prompt
    source and the tool-set connection.

    The binding is constructed privately for a candidate. A request takes one
    generation of it and keeps that generation for its whole life; the binding
    is released when its user is done, not when a newer generation is published.

func (b AgentBinding) WithScopedFace(session event.SessionID, only []string) AgentBinding
    WithScopedFace reports a copy of the binding carrying the dedicated
    reflection session and the tools only that session may see. The composition
    root calls it when it contributes a self-reflecting host agent.

type Authority struct {
	// Has unexported fields.
}

    Authority holds the read grants recorded for subjects: which target each
    subject may read. A check only reads the recorded grants and never records
    one, so asking about a target grants nothing.

func NewAuthority() *Authority
    NewAuthority returns an authority that holds no grants, so every read is
    refused until a grant is recorded.

func (a *Authority) CheckRead(ctx context.Context, subject Subject, target event.Address) error
    CheckRead reports whether one subject may read one target. A missing
    authority, an unnamed subject and a pair no grant covers all refuse the
    read, and the check records nothing.

func (a *Authority) GrantRead(ctx context.Context, subject Subject, target event.Address) error
    GrantRead records the read grant of one subject over one target. The subject
    and the target are named explicitly: a grant covers that pair alone and
    spreads to no neighbouring session.

type BindingHandle struct {
	// Binding is the binding generation this handle holds for the request.
	Binding AgentBinding
	// Ref is the stable reference to this borrow: the reference a delegated
	// request carries to BorrowDerived to inherit the generation this handle
	// holds.
	Ref BindingRef

	// Has unexported fields.
}
    BindingHandle holds the borrowed binding one request uses for the whole of
    its life and ends that use when the request is done.

    Release ends the use of the borrowed binding and is called when the
    request's actual use of the binding has finished and the work producing it
    has ended, never merely because a newer generation was published: a request
    already under way keeps the generation it took until then.

func (h *BindingHandle) Release(ctx context.Context) error
    Release ends the request's use of the borrowed binding. It answers once
    per handle: a handle already released is refused by name, so the use of one
    borrowed generation ends exactly once.

type BindingOwners struct {
	// Has unexported fields.
}
    BindingOwners resolves a restored target's owner against the current
    orchestration binding: the tool set the current effective generation holds
    for the owner. A target the owner's current tool set does not hold is
    refused by name with task.ErrTargetRemoved, so a restore or a replay refuses
    the re-delivery rather than faking it, silently re-routing it, or serving it
    from a stale generation. The holder is supplied at construction and nothing
    is read from a top-level singleton.

func NewBindingOwners(bindings *Bindings) *BindingOwners
    NewBindingOwners returns an owner resolution over one binding holder's
    current effective generation.

func (o *BindingOwners) OwnerOf(ctx context.Context, owner event.AgentID, target event.AgentID) (event.AgentID, error)
    OwnerOf reports the owner that target belongs to under the current
    orchestration binding: the owner whose current tool set still holds the
    target. An owner the binding does not hold and a target the owner's tool set
    does not hold are both refused with task.ErrTargetRemoved beside the cause,
    since either means the current binding carries no such target for that
    owner.

type BindingRef struct {
	// AgentID names the agent whose borrowed binding the reference names.
	AgentID event.AgentID
	// InstanceID identifies the holder that issued the reference, so a
	// reference minted by another holder or by a previous run of this one
	// never resolves against this one.
	InstanceID event.InstanceID
	// Generation names the generation as this holder numbered its
	// publications when the borrow was opened. A publication advances the
	// number and no two publications share one.
	Generation uint64
}
    BindingRef is the stable reference to one borrow: the initiating reference
    a delegated request carries so that it borrows the generation its initiator
    took rather than the generation effective at its own start.

    The reference names one agent of one published generation of this holder.
    Generation numbers come from this holder's publications only and are never
    chosen by a caller, and the instance identity is minted unguessable when
    the holder is created: the zero reference, one issued by another holder, one
    carried over from a previous run and a guessed one each name no borrow here.
    A reference is not a lease; it holds nothing and resolves only while the
    generation it names is still held.

type Bindings struct {
	// Has unexported fields.
}
    Bindings holds the live binding generation the state owner serves to
    requests and hands one generation to each request as its execution begins.

    - A held generation is replaced as a whole: a request under way keeps
    the binding its handle was opened with until it releases that handle,
    an input still queued takes the generation effective when its own execution
    begins, and the handles in use stay countable here. - The holder keeps the
    generations it issued references to, so a delegated request borrows the
    generation its initiator took, and a generation whose last hold is gone is
    dropped by name instead of being silently re-lent. - The hold protocol:
    an input holds the generation effective when it begins executing until it
    releases the handle it borrowed; a delegated input takes its hold on the
    initiating generation before it is queued and the queue hands that hold on
    to the executing request instead of borrowing again. - A publication moves
    no handle already borrowed, and a cancelled or refused input releases the
    hold it took. - A recovery counts the holds that were never released before
    it borrows again and re-establishes the ones it accounts for; a borrow it
    cannot account for is not recoverable, its reference is refused by name,
    and the current generation is never lent in its place.

func NewBindings() *Bindings
    NewBindings returns an empty binding holder that serves no generation yet.

func (b *Bindings) Borrow(ctx context.Context, agentID event.AgentID) (*BindingHandle, error)
    Borrow implements Borrow and opens one request's use of the binding that
    is effective at the moment the call arrives. The returned handle holds that
    binding for the whole life of the request and ends that use through Release.
    Its Ref names the borrow, so a delegated request inherits the generation
    this call took.

func (b *Bindings) BorrowDerived(ctx context.Context, ref BindingRef) (*BindingHandle, error)
    BorrowDerived implements Borrow and opens a delegated request's use of
    the binding of the generation the reference's borrow took. The returned
    handle holds that binding for the whole life of the delegated request,
    keeps its hold observable in Inflight, and ends that use through Release
    exactly once, as the initiating handle does. A reference this holder never
    issued — the zero reference, one issued by another holder, one carried over
    from a previous run or a guessed one — is refused as ErrBindingRefUnknown,
    and one whose initiating generation has already been released is refused
    as ErrBindingGenerationReleased; neither is silently served the generation
    effective at the delegated request's own start.

func (b *Bindings) Hold(plan StatePlan) error
    Hold makes one prepared plan's candidate bindings the effective generation
    the next borrow takes. A plan that carries no agent binding is refused.
    Each hold publishes one generation numbered here, so the number a reference
    carries comes from a real publication and is never chosen by a caller;
    the generation it supersedes is released once no borrow holds it.

func (b *Bindings) Inflight() int
    Inflight reports how many borrowed handles are still in use, so the holders
    of a superseded generation — including the delegated holds opened through a
    reference — are observable while they finish.

type Borrow interface {
	// Borrow returns a handle to the binding effective for one agent at the
	// moment the request begins executing, never one taken before the request
	// started. The borrowed generation is held by the returned handle for the
	// whole of the request's life.
	Borrow(ctx context.Context, agentID event.AgentID) (*BindingHandle, error)
	// BorrowDerived returns a handle to the binding of the generation the
	// reference's borrow took, for the whole of the delegated request's life:
	// the delegated request inherits its initiator's generation and is never
	// silently served the generation effective at its own start. A reference
	// this holder never issued is refused as ErrBindingRefUnknown, and one
	// whose initiating generation has already been released is refused as
	// ErrBindingGenerationReleased.
	BorrowDerived(ctx context.Context, ref BindingRef) (*BindingHandle, error)
}
    Borrow is the per-request borrowing face of the state owner: a request that
    begins executing takes the generation effective at that moment.

    The redline list (4 rules): MUST return the generation effective when the
    request begins executing, and hold it for the whole request. MUST serve a
    delegated request the generation its initiator took. MUST NOT bind a queued
    input in advance, nor swap the generation under a request already under way.
    MUST NOT serve a reference this holder never issued.

type Candidate struct {
	// Plan is the prepared state plan.
	Plan StatePlan
	// Resources is the ledger of the candidate-exclusive resources.
	Resources *Leases

	// Has unexported fields.
}
    Candidate is one prepared publication candidate: the state plan it
    carries and the resource ledger of the candidate-exclusive resources its
    construction acquired. The ledger is the candidate's own release face,
    so a candidate that leaves the publication frees exactly what it acquired
    and touches neither the shared faces nor the resources already in service.

func (c Candidate) WithWindow(previous Generation, previousFingerprint string, models, dimensions map[string]string, at time.Time) Candidate
    WithWindow returns a copy of the candidate carrying the decision window of
    the attempt: the generation it moves from, the model version of each agent
    and the outcome of each configuration dimension. The publication record
    committed for this candidate carries that window, so one generation switch
    is auditable from its record alone.

type Cause struct {
	// Source is the source file the failure comes from.
	Source string
	// Line is the normalized line within the source; it stays zero when the
	// failure names no line.
	Line int
	// Reason is the named reason the failure rests on.
	Reason string
	// Err is the failure the link wraps, kept so the chain stays matchable.
	Err error
}
    Cause is one link of a failure's cause chain: the source file the failure
    comes from, the normalized line within that source and the named reason it
    rests on, beside the failure the link wraps.

    The link is self-contained: a reader holding only the link knows which
    source and which line to look at and what named reason stopped the change.
    The wrapped failure is kept rather than flattened, so no link ever collapses
    a chain into one generic message.

func NewCause(source string, line int, reason string, err error) *Cause
    NewCause returns one cause chain link over the given source, normalized
    line and named reason, wrapping the failure it reports. The failure is kept
    beside the link rather than flattened into it.

func (c *Cause) Error() string
    Error reports the link as the source and normalized line it locates beside
    the named reason it rests on and the failure it wraps, so the rendered
    message reads as the chain it belongs to.

func (c *Cause) Unwrap() error
    Unwrap reports the failure the link wraps, so a caller matching the named
    refusal underneath matches it through the chain.

type CheckAnswer struct {
	// Name names the check this answer dispositions.
	Name CheckName
	// Verdict is the disposition reported.
	Verdict CheckVerdict
	// Reason states the ground the disposition rests on.
	Reason string
	// Scope names the surface the disposition covers.
	Scope string
	// Evidence lists the evidence the disposition cites.
	Evidence []string
}
    CheckAnswer is the recorded disposition of one governance check: the verdict
    beside the reason and scope it rests on and the evidence it cites.

type CheckName string
    CheckName names one governance check the publish precondition contract
    declares as required evidence for a publication.

type CheckVerdict int
    CheckVerdict is the disposition one governance check reports for one
    publication candidate.

const (
	// CheckUnanswered is the zero value and the conservative disposition: a
	// check that reports no disposition is never read as passing.
	CheckUnanswered CheckVerdict = iota
	// CheckPass reports a check whose evidence supports the publication.
	CheckPass
	// CheckReject reports a check that refuses the publication.
	CheckReject
	// CheckExempt reports a check that is not applicable to the candidate or is
	// explicitly disabled; its exemption is recorded beside its reason and scope
	// and counts as no passing evidence.
	CheckExempt
)
type ClaimState int
    ClaimState is the claim state of one accepted input, from pending through
    claimed to consumed.

const (
	// ClaimPending is the zero value: the input was accepted but no executor
	// has claimed it yet.
	ClaimPending ClaimState = iota
	// ClaimClaimed is an input one executor has claimed.
	ClaimClaimed
	// ClaimConsumed is an input whose consumption has completed.
	ClaimConsumed
)
type ConsumeReceipt struct {
	// Completed reports whether the consumption of the input finished.
	Completed bool
}
    ConsumeReceipt is the third mailbox time point: the receipt recorded when
    one accepted input was fully consumed.

type DurableCommit struct {
	// Has unexported fields.
}
    DurableCommit is the durable implementation of the task commit port:
    it stores one self-contained record per mutation identity through a durable
    fact log behind the sync barrier, and holds every committed notification
    as an open delivery obligation. A repeated record of a mutation identity
    already stored returns the fact already stored and records no second one
    — and never advances a delivery state, because an idempotent hit reports a
    stored fact and not a delivered notification. Only an explicit acceptance
    by the target moves a delivery, through Accept. It also keeps the receipt
    of each logical consumption a notification completed, so a DurableCommit
    opened over the same log owes no delivery for a notice the log confirms as
    consumed.

    DurableCommit holds no wrapper, binding or lease: the log it stores through
    is supplied at construction and nothing an earlier run captured is revived.

func NewEmptyDurableCommit(log durable.FactLog, uncertain task.UncertainProbe) *DurableCommit
    NewEmptyDurableCommit answers the commit of one fact log with no record read
    into it: every table is empty and the caller states the account afterwards
    through Seat, which reads the account a checkpoint states instead of the
    durable prefixes of the whole history. A boot that holds a checkpoint
    reads it that way; a boot that holds none seats beside no payload, and that
    fallback reads the whole log.

func (d *DurableCommit) Accept(ctx context.Context, notice task.Notice) (task.DeliveryAcceptance, error)
    Accept advances the delivery state of one notification to accepted.
    This is the only advance there is: a commit never moves a delivery,
    and an idempotent commit repeat leaves every notification owed and pending.
    A notification the commit holds no obligation for is refused by name.

func (d *DurableCommit) Commit(ctx context.Context, record task.CommitRecord) (task.CommitResult, error)
    Commit implements the task commit port. A record of a mutation identity the
    commit already stores returns the fact already stored and records no second
    fact — and advances no delivery state: the notifications of the stored
    fact stay owed and pending until their targets explicitly accept them.
    The same identity beside other content is refused by name, as is a record
    expecting another revision. The record opens a delivery obligation for each
    notification of its outbox no consumption receipt and no refusal has already
    closed, which is the obligation a recovery seat of the same record opens, so
    one account answers one owed set whichever path built it. A record is staged
    behind the sync barrier before the commit reports it committed, so a barrier
    that fails reports an uncertain outcome instead of a durable success.

func (d *DurableCommit) Declare(ctx context.Context, taskID event.TaskID, spec task.Spec) error
    Declare stores the admission material of one task — the task_spawned
    record — beside the commit facts of the same log, so a restore rebuilds
    the task from material the chain already carries. The trigger-source stamp
    of the admission travels inside that material: a restore reads the stamp
    the admission recorded instead of deriving one again. The declaration is
    idempotent for the same content and refuses to replace stored material with
    other content. It lands in the session the admission names (`Spec.Source`),
    and an address that names only an agent or only a session is refused by name
    before any key lands.

    The declaration is committed in two batches, because two consumers read it
    from two ranges. The first batch stages the declaration in the session it
    names and completes its barrier, so the task the account admits is the fact
    its source session holds. The second stages the derived `taskID → Source`
    index in the framework range and completes a barrier of its own; a failure
    there leaves the declaration in place and only the index missing, because
    the index is a cache of the declaration and the read that needs it repairs
    it. A failure of the first batch reports the undeclared outcome and confirms
    nothing, so no caller is answered a declaration the session does not hold.
      - The declaration is durable and the index is its cache: the task is
        admitted, and the read that needs the source repairs the entry

func (d *DurableCommit) Facts(taskID event.TaskID) []task.CommitRecord
    Facts returns the records the commit stored for one task, in commit order.

func (d *DurableCommit) HistoryTaskIDs(ctx context.Context) ([]event.TaskID, error)
    HistoryTaskIDs reports every task identity the log holds a fact for,
    across the whole history the storage carries: the tasks this account holds
    beside every task a checkpoint left on its chain.

    The read is the whole fact family of the log, so its cost is linear in the
    history — O(history) — and it belongs to a caller that asks for the history:
    a boot reads the account its checkpoint states and the tail past it and
    pays neither. A caller that names this set reads each task back by identity
    through Records, so the set alone costs the fact bodies the scan returns.

func (d *DurableCommit) LoadStats() LoadStats
    LoadStats reports the measured read cost of the load that built this
    DurableCommit. It is read-only; the caller cannot mutate the commit through
    it.

func (d *DurableCommit) Outbox(taskID event.TaskID) []task.OutboxNotice
    Outbox returns the notifications one task still owes delivery, each paired
    with its delivery-layer state, ordered by round, kind and sequence.

func (d *DurableCommit) OwedNotices() []task.OutboxNotice
    OwedNotices reports every notification the commit still owes delivery on,
    in the stable task, round, kind and sequence order: the open obligations
    of the account, beside which the ones a consumption receipt confirms never
    appear again.

func (d *DurableCommit) ReceiptsOf(taskID event.TaskID) task.Receipts
    ReceiptsOf answers the settle account one task's durable record holds:
    the consumption receipts it completed, the attempts its follow-up turns are
    and the refusals its targets answered, each ordered by the notice identity
    it names. A checkpoint states the account through it, so a boot reads the
    receipts of the tasks the checkpoint covers instead of scanning the durable
    prefixes of every task the storage ever held. The answer is filed per task,
    so it costs the receipts of that task and never those of the tasks the
    account holds beside it. The answer is a copy: the caller cannot change the
    account through it.

func (d *DurableCommit) Records(ctx context.Context, taskID event.TaskID) ([]task.TaskRecord, error)
    Records returns the durable fact chain of one task as restore links, in
    commit order: the admission link carries the stored task_spawned material,
    every later link carries its fact alone. A notification whose consumption
    receipt the log holds is left out of the outbox of its link, so a rebuild
    opens no delivery obligation for a notice already confirmed as consumed.

    A task this account does not hold is read by its own identity here, the
    first time a reader asks for its chain: a task that finished before the cut
    states no entry, so its record is answered on demand and no boot pays for a
    task nobody names. An identity the log holds no link for answers no chain.

func (d *DurableCommit) Rejections() []Rejection
    Rejections reports every refusal the commit holds, in the stable task,
    round, kind and sequence order of the notifications they answer.

func (d *DurableCommit) Revision(taskID event.TaskID) int64
    Revision returns the revision the task is at after the records stored for
    it.

func (d *DurableCommit) Seat(ctx context.Context, stated []byte, tail map[string]struct{}) error
    Seat reads the account this commit holds from the tasks one checkpoint
    states beside the records the storage committed past that cut, and states
    it without scanning the durable prefixes of a history those tasks already
    settled.

      - The covered part is seated from the entries themselves: the admission
        material, the mutation identities a repeat resolves against, the
        revision the next record expects and the consumption receipts, attempts
        and refusals the task holds, so a task a checkpoint states costs no
        durable key of any family and the load does not grow with the tasks the
        storage already settled. A task that finished before the cut states no
        entry, so the account holds no identity of it until a reader names it.
      - The increment is what the storage committed past the cut for the tasks
        the entries name: beside a tail that names keys, each stated task is
        read by its own identity from the session its declaration names, so a
        link that landed past the cut folds without reading the chain the entry
        covers. `tail` is what the storage committed past the cut — the keys the
        framework index and the facts of younger tasks landed under — and each
        task it names is read by its own identity in the session the index files
        it under. A tail that names no key states that nothing landed past the
        cut, so the entries cost no read at all.
      - The read is per session and never per store: an entry states the session
        its admission named, and the framework index answers the session of a
        task only the tail named, so one task costs the session it belongs to
        and the sessions beside it are opened by no read here. A tail task whose
        index the storage holds none of is resolved by the named repair scan,
        which is the read that pays the sessions it opens.
      - `tail` beside no cut is nil, and nil is not the empty set, because nil
        is a storage that states no cut at all: the account then reads the
        whole log, which is the boot with no cut to read from. An entry that
        states no receipt family is read back from its chain the same way,
        because a checkpoint written before those families existed cannot state
        the account of one — reading its missing keys as "no receipt" would owe
        every consumption it completed a second time.
      - A repeated Seat merges into the account the earlier one seated instead
        of replacing it: two session checkpoints each state the tasks of
        their own chain, so the second seat adds its tasks beside the first.
        A repeated seat of one cut states every task once, because a task
        identity is stated by the entry and by the record that repeats it.

func (d *DurableCommit) Seated() bool
    Seated reports whether this commit read the account it holds.

func (d *DurableCommit) TaskIDs() []event.TaskID
    TaskIDs returns every task this account holds, in identity order: the tasks
    a checkpoint stated beside the tasks the storage committed past its cut.
    The set is the open work of the account and costs no read of its own, so a
    boot asks it to name the chains it must fold and no chain of a task that
    finished before the cut appears in the answer. The whole history behind that
    account is HistoryTaskIDs, which is the read of a caller that asks for it.

type FileSnapshot struct {
	// Files are the contents fixed in the structural order of the binding.
	Files []FixedFile
	// Version is the content version fixed at this request boundary. It names
	// the contents this snapshot carries and never the structural generation.
	Version string
}
    FileSnapshot is the content version one request fixes at its boundary:
    the contents read in the structural order of the binding beside the version
    computed from exactly those contents.

    The snapshot is immutable once fixed: a later file change never rewrites it,
    so a request under way keeps the version it fixed and no historical snapshot
    pins a later request to its content.

type FileSource struct {
	// Has unexported fields.
}
    FileSource is the file source behind one agent's structural binding:
    it reads the prompt and skill contents the binding names at the request
    boundary and fixes the version one request uses.

    The read is a fresh read at every request boundary, so a file rewritten
    between two requests is read anew by the later one while the structural
    generation the binding belongs to stays where it is.

func NewFileSource(root string, skills skill.Repository) *FileSource
    NewFileSource returns the file source that reads prompt files under the
    given root and skill files through the given framework skill repository.
    The repository may be nil when the binding names no skill file; a skill read
    without one is refused by name.

func (s *FileSource) Fixate(ctx context.Context, prompt PromptSource) (FileSnapshot, error)
    Fixate reads the contents one request uses and fixes their version:
    the files are read in the structural order the binding carries and the
    version is computed from exactly the contents read. The read takes effect at
    once — no register, no evaluation and no precondition gate — and assigns no
    structural generation.

type FixedFile struct {
	// Ref is the file reference the content was read for.
	Ref config.FileRef
	// Content is the content read at this request boundary.
	Content string
}
    FixedFile is one file content fixed at a request boundary: the file
    reference it was read for beside the content read for this request.

type GenBuilder func(ctx context.Context, decl *config.Declaration, gen Generation) (GenResources, error)
    GenBuilder constructs the per-generation instance of one registered consumer
    from the declaration the candidate generation publishes. The builder
    installs the instance as the face the candidate's binding construction
    reads, and answers the exclusive resources the construction acquired.
    A builder that fails leaves the face it serves as it was.

type GenBuilt struct {
	// Name is the consumer's registered name.
	Name string
	// Resources is what the consumer's builder answered.
	Resources GenResources
}
    GenBuilt is one constructed consumer of one candidate generation: its
    registered name beside the resources its construction answered.

type GenInstances []GenBuilt
    GenInstances is the constructed consumer set of one candidate generation,
    in registration order.

func (g GenInstances) Release(ctx context.Context) error
    Release frees the exclusive resources of one built candidate generation in
    reverse registration order and once each, joining the failures it finds.
    It is the release a preparation that stopped after the consumers were built
    runs; a candidate that reached the publication entry is released by the
    entry's own candidate ledger instead.

func (g GenInstances) Restore()
    Restore puts the face each built consumer installed back, in reverse
    registration order. The publication path calls it when the candidate
    left without taking effect; the resources themselves are released by the
    candidate ledger or by Release.

type GenRegistration struct {
	// Name names the consumer. The candidate-exclusive registration of its
	// instance is keyed by GenLeaseKey under this name.
	Name string
	// BuildGen constructs the instance of one candidate generation.
	BuildGen GenBuilder
}
    GenRegistration is one consumer's mount on the generation-scoped registry:
    the name its exclusive registration is keyed by beside the builder that
    constructs its per-generation instance.

type GenRegistry struct {
	// Has unexported fields.
}
    GenRegistry is the generation-scoped consumer registry of one assembly.
    A consumer mounts itself through the option that wires it; the publication
    path drives the registry and never names a consumer.

func NewGenRegistry() *GenRegistry
    NewGenRegistry returns an empty generation-scoped consumer registry.

func (g *GenRegistry) Build(ctx context.Context, decl *config.Declaration, gen Generation) (GenInstances, error)
    Build constructs the per-generation instances of every registered consumer
    in registration order. A builder that fails refuses the whole candidate
    generation: the instances built before it are released and their faces
    restored, and the failure is the returned cause. The faces of a returned set
    stay installed until the publication path restores them.

func (g *GenRegistry) Consumers(gen Generation, leases []LeaseRef) []GenerationConsumer
    Consumers reports the registered consumers in build order beside whether the
    served generation's leases carry each consumer's exclusive registration.

func (g *GenRegistry) LockPublish()
    LockPublish acquires the publication entry lock of this registry.

func (g *GenRegistry) Register(reg GenRegistration) error
    Register mounts one consumer's builder. An empty name, a missing builder or
    a name already mounted refuses the registration by name, so a wiring mistake
    stops the assembly instead of silently dropping a consumer.

func (g *GenRegistry) UnlockPublish()
    UnlockPublish releases the publication entry lock of this registry.

type GenResources struct {
	// Resources carries the exclusive resources the construction acquired. Its
	// ReleaseAll frees them once each when the candidate is refused or the
	// generation retires, and never touches the shared faces or the resources
	// already in service. A consumer that acquires nothing exclusive carries
	// nil and is registered nowhere.
	Resources *Leases
	// Restore puts the face the previous generation served back. The
	// publication path calls it when the candidate did not take effect; a
	// candidate that published keeps its face installed.
	Restore func()
}
    GenResources is what one per-generation consumer construction answers:
    the ledger of the exclusive resources it acquired beside the restore that
    puts the previous face back when the candidate leaves without taking effect.

type Generation uint64

    Generation is the publication identity of one effective binding generation:
    the monotonically increasing number the sole publication entry assigns
    at each actual publication. The number, never the content fingerprint,
    names the publication: a byte-identical reload assigns no number and builds
    no new resource, and a rollback re-issues the previous full configuration as
    one more number beside freshly constructed live objects.

type GenerationConsumer struct {
	Name       string
	Exclusive  string
	Registered bool
}
    GenerationConsumer is one consumer of the generation-scoped registry: the
    name its registration is keyed by, the frozen key its exclusive registration
    takes in one generation, and whether the served generation carries that
    registration.

type GenerationFaces[F any] interface {
	Face(gen Generation) (map[event.AgentID]F, bool)
}
    GenerationFaces reports the per-generation native face of every declared
    agent of one generation.

type Governance interface {
	// Check evaluates one candidate plan and answers each check under the name
	// it is filed by.
	Check(ctx context.Context, plan StatePlan) (map[CheckName]CheckAnswer, error)
}
    Governance is the policy seam the publish precondition contract is enforced
    against: it evaluates one publication candidate and dispositions the checks
    by name. A deterministic stand-in of the real policy may be injected to
    check the publication mechanism; a stand-in's answers are mechanism evidence
    and carry no quality conclusion, and the formal quality assessment lives in
    the structural evaluation gate.

    The redline list (4 rules): MUST answer each check under the name it is
    filed by. MUST refuse a publication whose required check is missing.
    MUST NOT count an inapplicable or disabled check as evidence that passed.
    MUST NOT draw a quality conclusion from the answers of an injected stand-in.

type LeaseRef struct {
	// Kind names the resource kind.
	Kind string
	// Key identifies the resource within its kind.
	Key string
	// Ref is the release reference of the resource.
	Ref string
}
    LeaseRef is the registration of one candidate resource: the kind and key
    that name it and the reference the release path uses to release it once.

type Leases struct {
	// Has unexported fields.
}

    Leases is the resource ledger one candidate preparation accumulates: every
    candidate-exclusive resource is registered beside the release that frees
    it at the moment it is acquired, and a preparation that fails frees what it
    acquired in the reverse of the acquisition order and once each.

    The ledger carries only what the candidate itself acquired. A shared face
    or a resource already in service is registered nowhere here, so a failed
    preparation never touches it.

func NewLeases() *Leases
    NewLeases returns an empty candidate resource ledger.

func (l *Leases) Refs() []LeaseRef
    Refs returns the registrations in the order the resources were acquired.

func (l *Leases) Register(kind, key string, release func(context.Context) error) LeaseRef
    Register records one acquired resource beside the release that frees it and
    returns the registration the release path names it by. The release may be
    nil for a resource that owns nothing to free; such a registration is skipped
    by ReleaseAll.

func (l *Leases) ReleaseAll(ctx context.Context) error
    ReleaseAll frees every registered resource in the reverse of the acquisition
    order and exactly once each. A release that fails does not stop the releases
    behind it: its error is joined with the others into the returned error.

type LoadScan struct {
	Prefix  string
	Keys    int
	Bytes   int64
	Elapsed time.Duration
}
    LoadScan is the read cost of one prefix scan made while rebuilding
    DurableCommit at startup — the store this port writes through,
    never the framework checkpoint. Keys is the number of pairs returned,
    Bytes their total value length, and Elapsed the wall time of the read alone
    — folding the pairs into the commit tables happens after the measurement
    and is covered by the restore observation instead. It is a measurement,
    not a durable record.

type LoadStats struct {
	Scans []LoadScan
}
    LoadStats is the per-prefix read cost of the last load. The five entries
    appear in scan order; a load that returned early holds fewer entries.

type MailboxEntry struct {
	// Notice is the stable identity of the notification this entry accepted.
	Notice task.Notice
	// EventID is the identity of the committed fact this input points at. It is
	// recorded beside the notice's own fact reference and never chosen against
	// it: the entry's EventID and its Notice.Event always name the same
	// committed fact.
	EventID event.EventID
	// InvocationID is the responsibility range the call that produced the
	// accepted notification belongs to. It is recorded from the call identity
	// the delivery carries, and an entry beside no call identity keeps it
	// empty and resolves its invocation through its notice instead.
	InvocationID event.InvocationID
	// AcceptSeq is the monotonic acceptance sequence assigned at acceptance.
	AcceptSeq AcceptSeq
	// Claim is the claim state of the input.
	Claim ClaimState
	// Receipt is the consumption receipt, recorded when consumption completed.
	Receipt ConsumeReceipt
}
    MailboxEntry is one accepted input in a session's mailbox. The three
    time points it carries — acceptance, claim and consumption — are recorded
    separately and never overwrite one another. An entry is not an anonymous
    payload: beside the stable identity of the notification it accepted,
    it names the committed fact the input points at and the responsibility
    range the producing call belongs to, so a consumer traces the event,
    the invocation and the notification behind the entry back to their sources.

type MemoryStore struct {
	// Has unexported fields.
}

    MemoryStore is the in-memory implementation behind the Store face: it
    establishes one site per explicit address and instance, keeps the instance
    currently serving each address, and routes a notification to the site its
    delivery registration names. It keeps the business contract of a durable one
    and promises no recovery of its own.

func NewMemoryStore(authority *Authority, consumptions ...*DurableCommit) *MemoryStore
    NewMemoryStore returns an empty in-memory state store that checks reads
    against the given authority. An authority that is not present refuses every
    read. A consumption recorder, when one is supplied, receives the receipt of
    every completed logical consumption behind its own sync barrier before the
    mailbox confirms the entry, and serves the attempt record of every follow-up
    turn beside it; a store beside none keeps both in its own bookkeeping alone.
    The same account receives the feedback fact of every notification a
    target refused, so a restart over the same log reads the refusals the
    stopped process landed; a store beside none keeps its refusals in its own
    bookkeeping alone.

func (m *MemoryStore) AcceptNotice(ctx context.Context, notice task.Notice) error

    AcceptNotice implements Store.AcceptNotice: one notification enters the
    mailbox of the site its delivery registration names beside a monotonic
    acceptance sequence. The entry records the association to its source
    facts — the committed fact the notification points at, the responsibility
    range of the call that produced it, and the stable notification identity
    itself — so the entry is traceable back to the event, the invocation
    and the notification that produced it. Acceptance is idempotent by the
    notification's stable identity, so a replayed delivery records no second
    fact and keeps the target the first acceptance recorded.

    A route the mailbox cannot open is not a refusal: an address this run never
    established, or an instance another one replaced, names routing the delivery
    could not reach at all, so the notification stands undelivered for the
    next attempt instead of being recorded as an answer its target never gave.
    A target that closed its session did answer: the site refused the input,
    and that refusal is the feedback fact the criterion reads.

func (m *MemoryStore) AcceptNoticeClaimed(ctx context.Context, notice task.Notice) (WorkSeat, error)
    AcceptNoticeClaimed accepts one notification and claims its entry in the
    same critical section, so no resident consumer can take the entry between
    the two steps. It returns the site and sequence actually claimed. A replay
    claims a still-pending entry in its original site; an entry another executor
    already claimed or consumed is refused with ErrClaimConflict.

func (m *MemoryStore) Attempt(ctx context.Context, notice task.Notice) (SettleAttempt, bool, error)
    Attempt reports the attempt record of one notification and whether
    this mailbox holds one at all: the record of the one follow-up turn
    the notification started, beside the terminal that turn ended on.
    A durable account behind the mailbox answers from the log, so a process
    that starts over the same log reads the attempt the stopped process left;
    a mailbox beside none answers from its own bookkeeping alone. A record
    the durable account could not reach is reported by name beside no answer,
    so a caller that drives a turn on "no attempt" never drives it on a read the
    storage did not complete.

func (m *MemoryStore) Claim(ctx context.Context, addr event.Address, instance event.InstanceID, seq AcceptSeq) error
    Claim moves one accepted input from pending to claimed in the mailbox of the
    site named. The acceptance sequence stays as acceptance assigned it and the
    consumption receipt stays unrecorded until consumption completes.

func (m *MemoryStore) CloseSession(ctx context.Context, addr event.Address) error
    CloseSession implements Store.CloseSession. It closes the own side of
    the site currently serving the address: new input is refused while the
    obligations already accepted stay readable and settleable.

func (m *MemoryStore) Consume(ctx context.Context, addr event.Address, instance event.InstanceID, seq AcceptSeq) error
    Consume records the consumption of one claimed input in the mailbox of
    the site named: the entry moves to consumed, its receipt records the
    completion and the consumption position advances over the longest contiguous
    completed prefix of the acceptance sequences. A completion beside an earlier
    unfinished entry is recorded on its own entry while the position stays
    before the hole it leaves. An entry already consumed is refused by name
    — the receipt of the completed consumption stands as the settled record,
    and a repeat adds nothing the first consumption did not already record — and
    an entry no executor claimed is refused.

func (m *MemoryStore) Establish(ctx context.Context, addr event.Address, instance event.InstanceID) (*Session, error)
    Establish implements Store.Establish. One explicit address and instance
    names one site: establishing the address on another instance retires the
    instance that held it, so input aimed at the retired instance is refused
    while the obligations already accepted there stay readable. The pair already
    serving the address returns its own bookkeeping.

func (m *MemoryStore) InstanceOf(addr event.Address) event.InstanceID
    InstanceOf reports the runtime instance that currently serves one address,
    and the empty identity beside an address this store never established.
    A report of a site reads it to name the reader's own instance beside the
    address, so the instance a judgment names is the one that owns the site now
    rather than the one a caller remembered.

func (m *MemoryStore) Publish(ctx context.Context, plan StatePlan) (Publication, error)
    Publish implements Store.Publish and reports that the memory store carries
    no effective binding publication.

func (m *MemoryStore) Reclaim(ctx context.Context, addr event.Address, instance event.InstanceID, seq AcceptSeq) error
    Reclaim reasserts the claim of one mailbox entry an earlier claim left
    unfinished, so an executor that stopped beside a claim picks the same input
    up again and finishes it. The acceptance sequence and the claim state stay
    as acceptance and the first claim recorded them: an entry still pending is
    claimed through Claim, and an entry whose consumption completed is refused
    by name.

func (m *MemoryStore) RecordAttempt(ctx context.Context, notice task.Notice, attempt SettleAttempt) error
    RecordAttempt records one attempt of a notification's follow-up turn:
    the empty terminal marks the turn in flight, and a terminal marks the one it
    ended on. A durable account behind the mailbox stages the record behind its
    sync barrier before this returns, so a caller that read the record back from
    a second process reads the same attempt; a record the account already holds
    with the same content stages no second pair, and a write the account refused
    is reported instead of confirmed.

func (m *MemoryStore) Refused(notice task.Notice) bool
    Refused reports whether one notification already carries a refusal:
    the refusal is that notification's consumption result, so the rest criterion
    reads it instead of waiting on a delivery the target will never accept.

func (m *MemoryStore) Rejections() []Rejection
    Rejections reports the feedback fact of every notification a target refused,
    across the durable account this store was opened over and the refusals of
    this process, ordered by task, round, kind and sequence so the same account
    always answers in the same order. A refusal names the notification it
    answered, so a reader decides which notification is answered and which one
    is still owed.

func (m *MemoryStore) Release(ctx context.Context, addr event.Address, instance event.InstanceID, seq AcceptSeq) error
    Release returns one claimed input to the pending pool of the mailbox of
    the site named, so an executor that stopped beside a claim hands the work
    back instead of holding it forever: the next claim picks the same input up
    again and finishes it. An entry still pending is refused as not claimed,
    and an entry whose consumption completed is refused by name: a settled entry
    never returns to work.

func (m *MemoryStore) Site(ctx context.Context, subject Subject, addr event.Address, instance event.InstanceID) (*Session, error)
    Site returns a copy of the bookkeeping one established site holds, for the
    subject and instance named. A read is answered only beside a recorded grant,
    and a target no site serves is refused rather than established.

func (m *MemoryStore) TrackDelivery(ctx context.Context, taskID event.TaskID, target task.HandoffTarget) error
    TrackDelivery registers where the future notifications of one task are
    delivered: the target address and the target instance that receive them.
    The registration is the delivery grant a notification is accepted beside,
    a later registration reroutes what is not yet accepted, and the target of an
    accepted notification stays as its acceptance recorded it.

func (m *MemoryStore) Unconsumed() []WorkSeat
    Unconsumed reports every mailbox entry whose consumption has not completed,
    across every site this store holds, ordered by address, instance and
    acceptance sequence so the same account always answers in the same order.
    An entry an executor claimed but has not consumed yet still owes its work
    and stays listed until its consumption completes.

type Occupancy struct {
	// Has unexported fields.
}

    Occupancy holds the execution occupancy of the session sites: the one
    model decision each site may have in flight, and the queued inputs a caller
    withdrew from execution before any decision started on them.

    The occupancy ledger is decoupled from the mailbox acceptance path:
    an input is accepted and a queued input is withdrawn while a slow model
    decision holds the slot, and neither path waits for that decision to end.
    A queued input is never bound to a binding in advance, so it takes what is
    effective when its own execution begins.

func NewOccupancy() *Occupancy
    NewOccupancy returns an empty execution occupancy ledger: no session holds a
    decision slot and no queued input is withdrawn.

func (o *Occupancy) Occupy(addr event.Address, instance event.InstanceID, invocation event.InvocationID, decision event.DecisionID) error
    Occupy takes the session decision slot of one site for the named invocation
    decision, so at most one effective model decision runs per session. A slot
    another invocation already holds refuses the second occupant by name.

func (o *Occupancy) Slot(addr event.Address, instance event.InstanceID) (event.InvocationID, event.DecisionID, bool)
    Slot reports the invocation and decision holding the session decision slot
    of one site, or that no decision is in flight there.

func (o *Occupancy) Vacate(addr event.Address, instance event.InstanceID, invocation event.InvocationID) error
    Vacate releases the session decision slot of one site, so the queued inputs
    of the session take their turn. The invocation named must be the one holding
    the slot; any other name is refused.

func (o *Occupancy) Withdraw(addr event.Address, instance event.InstanceID, seq AcceptSeq) error
    Withdraw removes one queued input from execution beside the site that
    accepted it: the input stays accepted and readable in the mailbox, and it
    is never started on a decision. Withdrawal is recorded immediately and never
    waits for a decision in flight to end.

func (o *Occupancy) Withdrawn(addr event.Address, instance event.InstanceID, seq AcceptSeq) bool
    Withdrawn reports whether the queued input at one acceptance sequence was
    withdrawn from execution beside the site named.

type OrgPlan struct {
	// Declaration is the pure declaration this plan was compiled from.
	Declaration *config.Declaration
	// Baseline is the version baseline the plan was compiled against. At the
	// commit point it is re-checked: a plan whose baseline was already advanced
	// is discarded instead of overwriting the newer publication.
	Baseline string
	// Fingerprint is the canonical organization fingerprint of the declaration.
	Fingerprint string
	// Changes lists the declaration-level change entries.
	Changes []PlanChange
	// NextPrompt is the next effective prompt the change produces.
	NextPrompt string
}

    OrgPlan is the pure declaration plan one configuration change compiles to:
    the declaration it comes from, the baseline and fingerprint that identify
    it, the declaration-level change entries, and the next effective prompt.

    The plan carries the declaration itself rather than a second copy of the
    agent list, so the declaration stays the single source of truth for the
    agent graph. Its fingerprint is the canonical organization fingerprint of
    the declaration and covers only the declaration surface.

type PlanChange struct {
	// Kind classifies the change.
	Kind PlanChangeKind
	// AgentID names the agent the change applies to.
	AgentID event.AgentID
	// Summary is a short readable summary of the declaration the change carries.
	Summary string
}
    PlanChange is one declaration-level change entry: its kind, the agent it
    applies to, and a short summary of the declaration it carries.

type PlanChangeKind int
    PlanChangeKind classifies one declaration-level change entry as an added,
    updated or removed agent declaration.

const (
	// PlanChangeAdded is an agent declaration the change adds.
	PlanChangeAdded PlanChangeKind = iota
	// PlanChangeUpdated is an agent declaration the change updates.
	PlanChangeUpdated
	// PlanChangeRemoved is an agent declaration the change removes.
	PlanChangeRemoved
)
type PromptSource struct {
	// Files is the ordered structural binding of prompt and skill files.
	Files []config.FileRef
	// Version is the content version fixed at the request boundary.
	Version string
}
    PromptSource is the prompt source of one agent: the structural binding that
    names which files the prompt is assembled from, in order, and the content
    version fixed for one request.

    The structural binding belongs to the published generation, while the
    content is read and fixed at the request boundary, so a file may change
    without a new generation.

type Publication struct {
	// Generation is the monotonically increasing number assigned to each actual
	// publication. Reloading byte-identical content yields no new generation.
	Generation uint64
	// Fingerprint is the organization fingerprint of the published declaration.
	Fingerprint string
	// Baseline is the version baseline the publication was admitted against.
	Baseline string
}
    Publication records one admitted publication of an effective binding:
    the monotonically increasing generation, the fingerprint it published and
    the baseline it was admitted against.

type PublicationRecord struct {
	// Generation is the generation the publication assigned.
	Generation Generation
	// Fingerprint is the organization fingerprint the publication published.
	Fingerprint string
	// Result reports how the publication took effect.
	Result PublishResult
	// RollbackSource names the generation the content came back from; it stays
	// zero for a publication built from a fresh change.
	RollbackSource Generation
	// Checks carries every check disposition the publication recorded, each
	// self-contained.
	Checks []CheckAnswer

	// Has unexported fields.
}
    PublicationRecord is the self-contained ledger unit of one publication: the
    generation it assigned, the fingerprint it published, the result it took and
    the generation its content came back from, beside every check disposition
    it recorded so an exemption stays visible with its reason and scope.
    The unit is committed through the publication recorder alone and shares no
    commit with a task finality transition or a pending notification.

func (r PublicationRecord) DimensionOutcomes() map[string]string
    DimensionOutcomes reports the outcome of each configuration dimension the
    recorded attempt judged, keyed by "agent|dimension", as a copy the caller
    owns.

func (r PublicationRecord) ModelVersions() map[string]string
    ModelVersions reports the model version each agent runs after the recorded
    attempt, keyed by agent id, as a copy the caller owns.

func (r PublicationRecord) PreviousFingerprint() string
    PreviousFingerprint reports the fingerprint the recorded attempt moved from.

func (r PublicationRecord) PreviousGeneration() Generation
    PreviousGeneration reports the generation the recorded attempt moved from,
    and zero for a record that carries no window.

func (r PublicationRecord) RecordedAt() time.Time
    RecordedAt reports the time the recorded attempt was recorded, and the zero
    time for a record that carries no window.

func (r PublicationRecord) WithWindow(previous Generation, previousFingerprint string, models, dimensions map[string]string, at time.Time) PublicationRecord
    WithWindow returns a copy of the record carrying the decision window of
    the attempt: the generation it moved from, the model version of each agent
    and the outcome of each configuration dimension. The maps are copied,
    so a caller mutating them afterwards changes no recorded window.

type PublicationRecorder interface {
	// CommitPublication stores one publication record.
	CommitPublication(ctx context.Context, record PublicationRecord) error
}
    PublicationRecorder is the port one publication record is committed through:
    one self-contained unit per publication, beside the task commit port and
    never inside a task commit record.

    The redline list (3 rules): MUST commit one self-contained record per
    publication. MUST keep the publication record outside any task commit
    record. MUST NOT report a publication as recorded before its record is
    stored.

type PublishContract struct {
	// Required names the checks one publication must carry a disposition for.
	Required []CheckName
}
    PublishContract is the publish precondition contract: the checks one
    publication must carry a disposition for. A contract that requires no
    check refuses every publication, so silence is missing evidence and never a
    passing disposition.

type PublishOutcome struct {
	// Publication is the publication in effect once the attempt ended.
	Publication Publication
	// Result reports how the attempt took effect.
	Result PublishResult
}
    PublishOutcome is what one publication attempt reports: the publication in
    effect beside the result of the attempt. A refusal reports the zero outcome
    beside the error that names it.

type PublishResult int
    PublishResult reports how one publication attempt took effect.

const (
	// PublishUnchanged is the zero value: the attempt published nothing because
	// the candidate carries the content already in effect.
	PublishUnchanged PublishResult = iota
	// PublishApplied is a publication that took effect as one new generation
	// built from a fresh change.
	PublishApplied
	// PublishRolledBack is a publication that took effect as one new generation
	// built from the previous full configuration.
	PublishRolledBack
)
type Publisher struct {
	// Has unexported fields.
}
    Publisher is the sole publication entry over one binding holder:
    the startup generation, a lazy or manual reload and a rollback each publish
    through this entry, and no second path switches the effective binding.
    The entry keeps the candidate construction apart from the publication:
    the baseline re-check, the governance dispositions and the record commit
    each end before the effective binding, the generation number, the rollback
    source and the recorded diagnostics switch as one commit.

    A failure before the switch leaves the effective binding untouched and frees
    the candidate-exclusive resources in the reverse of the construction order;
    the shared faces and the resources already in service stay out of that
    release. A superseded generation keeps its resources while a request still
    holds it and retires when the last hold is gone.

func NewPublisher(bindings *Bindings, contract PublishContract, governance Governance, records PublicationRecorder) *Publisher
    NewPublisher returns the publication entry over one binding holder:
    the publish precondition contract to enforce, the governance to ask and the
    recorder to commit each publication record through. The entry starts with no
    generation published, so no rollback source exists yet.

func (p *Publisher) Adopt(ctx context.Context, cand Candidate, record PublicationRecord) error
    Adopt restores the publication a restarted process reads from its durable
    ledger as the binding generation in effect, without publishing anything:
    the holder is seeded to the recorded number, the candidate plan is held at
    that very generation and no record is committed, because the publication
    the record names already happened. It is the restart-reconciliation path of
    the sole entry, never a second publication path, and it refuses a candidate
    whose fingerprint the record does not name, a recorded generation of zero
    and a holder that already published a generation of its own.

func (p *Publisher) Baseline() string
    Baseline returns the version baseline a candidate records at construction.
    The commit point re-checks the recorded value and discards the candidate if
    a publication advanced it while the candidate was being constructed.

func (p *Publisher) Borrow(ctx context.Context, agentID event.AgentID) (*BindingHandle, error)
    Borrow implements Borrow and opens one request's use of the binding
    effective at the moment the call arrives, through this entry. The returned
    handle carries the retirement drain beside the borrow: releasing it ends the
    use and advances the retirement of the generation the request held.

func (p *Publisher) BorrowDerived(ctx context.Context, ref BindingRef) (*BindingHandle, error)
    BorrowDerived implements Borrow and opens a delegated request's use of
    the generation its initiating borrow took, through this entry and with the
    retirement drain beside it. A reference this holder never issued is refused
    by name, exactly as it is on the borrowing face.

func (p *Publisher) Current() Publication
    Current returns the publication in effect: the generation, the fingerprint
    it published and the baseline it was admitted against. The zero publication
    stands while nothing has been published.

func (p *Publisher) ObserveRetirements(record func(context.Context, Generation) error)
    ObserveRetirements attaches the record this entry writes once a generation's
    exclusive resources are freed: the generation the drain retired, stated
    after the release that freed it. The record never triggers a release.

func (p *Publisher) Publish(ctx context.Context, cand Candidate) (PublishOutcome, error)
    Publish runs one prepared candidate through the sole publication entry
    and reports how the attempt took effect. The candidate records the
    baseline of the entry at construction, and the commit point re-checks it:
    a candidate whose baseline a newer publication advanced is discarded instead
    of overwriting that publication. A candidate carrying the fingerprint
    already in effect publishes nothing: no generation is assigned, no record is
    committed and no resource enters service.

    A publication commits its record before the switch, so a record that cannot
    be committed refuses the publication and the effective binding stays as
    it was. An error returned beside an applied outcome reports a retirement
    release that failed after the publication took effect.

func (p *Publisher) Rollback(ctx context.Context, cand Candidate) (PublishOutcome, error)
    Rollback re-publishes the previous full configuration through the same
    entry and reports how the attempt took effect. The candidate carries that
    configuration rebuilt beside freshly constructed live objects: no retired
    execution object is restored, and the rollback assigns one more generation
    even when the content matches the one in effect.

func (p *Publisher) RollbackConfig() (OrgPlan, bool)
    RollbackConfig returns the previous full configuration the rollback rebuilds
    and whether one exists. The caller rebuilds it beside freshly constructed
    live objects and submits that candidate through Rollback; the source stays
    the same across consecutive rollbacks.

func (p *Publisher) TrackGeneration(ctx context.Context, gen Generation, resources *Leases) error
    TrackGeneration records the exclusive resources of one generation the
    restart reconciliation rebuilt: they are freed once that generation retires,
    through the same drain a published candidate's resources go through, and
    a generation still in service keeps them. Nothing is published here — the
    adoption already records the generation on the chain — and the drain runs at
    once so a generation that never entered service releases what it acquired.

type Rejection struct {
	Notice   task.Notice      `json:"notice"`
	Target   event.Address    `json:"target"`
	Instance event.InstanceID `json:"instance"`
	Reason   string           `json:"reason"`
	At       time.Time        `json:"at"`
}
    Rejection is the durable feedback fact of one notification a target refused:
    the identity of the notification it answers, the routing the delivery was
    offered to, and the reason the target gave. The record is the consumption
    result of that notification, so a DurableCommit opened over the same log
    reads the refusal back and owes the notification no delivery a second time.

func (r Rejection) Feedback() event.Event
    Feedback reports the refusal as the feedback fact it is: an audit fact of
    the target address, carrying the notification it answers beside the reason
    in its metadata and no model payload in its message, so the fact enters no
    model request.

type Session struct {
	// Address is the explicit address this site was established for.
	Address event.Address
	// Instance is the runtime instance that owns the site; a site rebuilt under
	// the same name belongs to a different instance.
	Instance event.InstanceID
	// Mailbox is the acceptance log of the site: one entry per accepted input,
	// in the monotonic order acceptance assigned.
	Mailbox []MailboxEntry
	// Consumed is the consumption position of the mailbox: the longest
	// contiguous completed prefix of the acceptance sequences. Every sequence
	// at or below the position completed its consumption, and the position
	// never advances past an earlier sequence left unfinished: a completion
	// beside a hole is recorded on its own entry while the position stays
	// before the hole. The position is therefore safe to resume after and
	// never a watermark that discards the entries below it. A new input is
	// accepted without waiting for this position to advance.
	Consumed AcceptSeq
}

    Session is the state owner's site for one explicit (agent, session) address:
    the mailbox bookkeeping of the site.

type SessionMaterial struct {
	// Payload is the holder's recoverable state about the chain, as JSON.
	Payload []byte
	// RequiredFacts names the committed facts a restore of Payload reads back. The
	// registry states them in identity order beside the payload; the holder states
	// each identity once.
	RequiredFacts []event.EventID
}
    SessionMaterial is the state one holder states about one agent session
    chain: the slice payload it delegates to the framework beside the committed
    facts a restore of that payload still reads back. RequiredFacts is the
    holder's own reading of the state it saved — the identities a restart
    presents or restores from the chain — never a list the framework derives
    from the payload, which stays the holder's business.

type SettleAttempt struct {
	// Terminal is the terminal the driven turn ended on, empty while the turn
	// is in flight.
	Terminal string `json:"terminal,omitempty"`
}
    SettleAttempt is the durable record of the one follow-up turn a notification
    started: the terminal that turn ended on, and empty while the turn is in
    flight. The record answers one question for the settle pump — whether a turn
    already drove this notification to its terminal — so a process that starts
    over the same log closes the entry beside the landed turn instead of driving
    a second one. It says nothing about delivery: the consumption receipt is the
    record of a delivered answer, and the two records are read as one account.

type SkillLoad struct {
	// Skill is the skill name the load was asked for.
	Skill string
	// Agent is the agent whose request carried the load.
	Agent string
	// Loaded reports whether the skill body was read and fixed.
	Loaded bool
	// Version is the content version of the fixed body. It names the body
	// fixed at one request boundary and never a structural generation.
	Version string
	// Body is the skill body fixed at the request boundary that loaded it.
	Body string
	// Reason reports why a load that did not succeed failed.
	Reason string
}
    SkillLoad is the load state one skill load left in the state owner: the
    skill and agent it names, whether it loaded, the content version it fixed at
    that request boundary beside the body fixed with it, and the reason a load
    that did not succeed reports.

type StatePlan struct {
	// Plan is the declaration plan the candidates were constructed from.
	Plan OrgPlan
	// Agents holds the candidate live binding of each agent, keyed by agent
	// identity.
	Agents map[event.AgentID]AgentBinding
	// Leases lists the candidate resources that were registered while the
	// candidates were constructed, in construction order.
	Leases []LeaseRef
}
    StatePlan is what a configuration change prepares before it is admitted:
    the declaration plan together with the candidate live binding of every agent
    and the candidate resource registrations.

    The plan is admitted as a whole. A candidate that is refused or fails part
    way through construction releases only its own resources, so the shared face
    and the live bindings already in effect are never touched.

type StateRegistry struct {
	// Has unexported fields.
}
    StateRegistry is the ordered account of the state holders mounted on
    one runtime. The order is the registration order, never map iteration,
    so the same wiring aggregates the same slice order and a checkpoint renders
    the same bytes for the same state.

func NewStateRegistry() *StateRegistry
    NewStateRegistry returns an empty state registry.

func (r *StateRegistry) Names() []string
    Names reports the mounted state slice names in registration order.

func (r *StateRegistry) ObservationDrivers() []string
    ObservationDrivers reports the mounted holders that declare an observation
    drive, in registration order. The names are what a recovery states it folded
    without driving: the seam's pass folds state alone, and the owner of each
    duty starts it after the recovery returned.

func (r *StateRegistry) PendingRestore() []string
    PendingRestore reports the state slices a restore named that no mounted
    holder states yet, in name order. A wiring that answers no name once it is
    complete has restored every slice the checkpoint carries.

func (r *StateRegistry) Reduce(ctx context.Context, evt event.Event) error
    Reduce folds one committed fact into the derived state of every mounted
    holder that derives its state from facts, in registration order, and answers
    the first refusal by the holder that made it. An unapplied fact prevents a
    checkpoint of its state until a later successful pass over that identity
    resolves the refusal. A pass clears only the refusal it read when it began,
    so a refusal recorded during that pass stands. Holders without a reducer
    face are not asked; no observation driver is invoked.

func (r *StateRegistry) ReduceRepeat(ctx context.Context, evt event.Event) error
    ReduceRepeat folds one fact the chain already carries into the derived
    state of every mounted holder, under the same order and the same refusal
    account Reduce keeps. A holder that declares the repeat face is told the
    fact repeats one the chain holds, so a sequence is not asked to state an
    identity twice; every other holder is folded as a filing commit folds it,
    because a fold idempotent by the identity the fact carries answers the same
    state either way.

func (r *StateRegistry) Register(holder Stateful) (func() error, error)
    Register mounts one holder and answers the disposer that unmounts it. A
    holder naming no state and a name already mounted refuse the registration by
    name, so a wiring mistake stops the assembly instead of silently overwriting
    a slice another consumer owns. The disposer refuses by name while the
    holder declares unfinished work: the obligations are the slice's own,
    and unmounting it would state them nowhere, so the holder keeps the name,
    the state and the accounts until it settles. A slice that owes nothing
    leaves as it registered.

func (r *StateRegistry) RestoreEmptyState(ctx context.Context) error
    RestoreEmptyState restores every mounted holder from the state a cut
    that states no slice carries: the empty state. A boot whose tier holds no
    checkpoint states that cut, so it restores the holders the way a filed
    cut restores them instead of skipping them, and the replay past the cut
    rebuilds each one — past the zero cut that replay is the whole chain.
    The restore is the framework's, so a holder that can state itself from what
    it serves states that work here instead of through a reader of its own:
    the mailbox seats the obligations its durable account still owes beside
    the ones a cut states, by the notification identity acceptance answers to.
    A holder that refuses the empty state refuses the boot by name, because a
    runtime that starts beside a holder it could not restore reads work it does
    not hold.

func (r *StateRegistry) RestoreState(ctx context.Context, slices []event.CheckpointSlice) error
    RestoreState hands every stated slice to the holder that owns it, in the
    order the checkpoint states. A slice no mounted holder owns is reported by
    name instead of dropped: a checkpoint whose state cannot be restored is not
    a checkpoint this runtime can start from.

func (r *StateRegistry) SessionRequiredFacts(ctx context.Context, addr event.Address) ([]event.EventID, error)
    SessionRequiredFacts reports the committed facts a restart of one agent
    session chain still reads back: the read dependencies every mounted holder
    states beside the material it states about that chain, gathered in identity
    order. The list is the chain's retention on the fact side — the chain keeps
    the events its consumers declare they read back and never the ones they
    already folded into the state they stated — and the framework answers it
    from the declarations alone: no payload is parsed, so a holder's private
    wire stays its own business and no reader of the chain learns state the
    holder did not state.

    A chain whose holders state no material reads nothing back and answers no
    fact. That is not the same as a chain whose material names no dependency: a
    holder may state its state without reading one committed fact to restore it.

func (r *StateRegistry) SnapshotSessionState(ctx context.Context, addr event.Address) ([]event.CheckpointSlice, error)
    SnapshotSessionState aggregates the state the mounted holders state about
    one agent session chain, in registration order. A holder that keeps no
    state of a session is asked nothing and states no slice, so the checkpoint
    of one chain is the size of that chain's state and never of the account the
    run holds beside it. Each holder answers its material — the payload beside
    the committed facts its restore reads back — and the slice states both,
    so the retention of the chain reads which events still serve this cut
    instead of guessing from the payload. The address is the full one, so two
    agents sharing a session id state the chain of the agent the cut names and
    never the other agent's. The same read rules hold as for the whole account:
    no framework lock is held across the holders' reads, and a holder that
    refuses to state itself refuses the whole cut by name rather than filing
    a checkpoint missing its slice. A fact some holder has not applied refuses
    this cut as it refuses the whole account's: the framework keeps no session
    measure of its own to scope a refusal by — the holder that refused the
    fact reads it by the session it is delivered to, the chain by the session
    that owns it — so the refusal holds every cut until the same identity lands
    again.

func (r *StateRegistry) SnapshotState(ctx context.Context) ([]event.CheckpointSlice, error)
    SnapshotState aggregates the state of every mounted holder in registration
    order. A holder that fails to state its state refuses the whole snapshot by
    name: a checkpoint missing one slice would restore that consumer beside an
    empty state, which is worse than filing no checkpoint at all. A fact some
    holder has not applied refuses the cut for the same reason one step earlier:
    the state a cut states is the state a restart starts from, and a cut taken
    past an unapplied fact would start the next boot beside a consumer the chain
    has already left behind. The reads happen with no framework lock held and
    take only the holder's own, so a holder that is committing beside the cut
    answers it instead of waiting on it.

type Stateful interface {
	// StateName is the name the slice is keyed by in a checkpoint.
	StateName() string
	// SnapshotState states the recoverable state as JSON. The read is pure: the
	// state the holder already derived, with no flush, commit or blocking wait.
	SnapshotState(ctx context.Context) ([]byte, error)
	// RestoreState puts one snapshot back. A payload the holder does not recognize is
	// refused by name rather than restored as an empty state.
	RestoreState(ctx context.Context, payload []byte) error
}
    Stateful is one consumer's recoverable state as the framework sees it:
    the name the slice is keyed by, the state it states, and the restore that
    puts that state back. The payload is the holder's own business — it is JSON,
    and no other holder and no reader of the checkpoint interprets it.

    The snapshot is a pure read: it states the state the holder already derived
    and never flushes, commits, asks another party for work, or waits for a
    lock a commit of its own holds. The framework reads every slice at the quiet
    point of the fact pipeline with no lock of the run held, so a holder that
    commits under its own lock (the task registry's durable commit, the host's
    settlement write) can never wait on the cut that is asking it for its state.
    A holder whose state follows a fact it committed applies that fact inside
    the commit's flight, never after it, so the state read at the quiet point
    states every fact the cut covers.

func NewMailboxState(store *MemoryStore) Stateful
    NewMailboxState returns the mailbox's recoverable state as the framework
    sees it: the slice one mailbox store states and restores.

type Store interface {
	// Establish creates the session site for one explicit (agent, session)
	// address on the given runtime instance and returns it. The address is never
	// defaulted to a most-recent session, and rebuilding an agent under the same
	// name yields a different instance.
	Establish(ctx context.Context, addr event.Address, instance event.InstanceID) (*Session, error)

	// Publish admits a fully prepared plan as the next effective binding
	// generation and returns the publication record. A plan whose baseline was
	// already advanced is discarded instead of overwriting the newer
	// publication, and reloading byte-identical content yields no new
	// generation.
	Publish(ctx context.Context, plan StatePlan) (Publication, error)

	// CloseSession closes the session's own side: new input is refused while the
	// accepted obligations of the site are kept for a recoverable path.
	CloseSession(ctx context.Context, addr event.Address) error

	// AcceptNotice accepts one notification into the mailbox of the target
	// session. Acceptance is idempotent by the notification's stable identity,
	// so a replayed delivery records no second fact, and acceptance never waits
	// for a slow model decision.
	AcceptNotice(ctx context.Context, notice task.Notice) error
}
    Store is the state owner's shared face: the composition root establishes
    the agent and session sites here, admits one prepared plan as the next
    effective binding generation, closes a session's own side, and forwards the
    notifications a task intends to deliver.

    The redline list (4 rules): MUST establish the shared face before any
    candidate binding is prepared. MUST discard a candidate whose baseline was
    advanced during its preparation. MUST NOT overwrite a newer publication
    with an expired candidate, or derive a new generation from byte-identical
    content. MUST NOT default an address to a most-recent session or drop the
    accepted obligations of a closed site.

type Subject string
    Subject is the trusted identity one read is checked against. A read is
    answered for a subject only beside a grant recorded for that subject and
    target.

type ToolKind string
    ToolKind names the native family one registered tool belongs to.

const (
	// ToolKindFile marks a tool of the native file tool set.
	ToolKindFile ToolKind = "file"
	// ToolKindSkill marks a tool of the native skill family.
	ToolKindSkill ToolKind = "skill"
	// ToolKindFunction marks a contributed native callable tool, including the
	// function-tool shape.
	ToolKindFunction ToolKind = "function"
)
type ToolResource struct {
	// Name is the tool name the request carries.
	Name string
	// Kind is the native family the tool belongs to.
	Kind ToolKind
	// Source names where the tool was constructed from.
	Source string
}
    ToolResource is the registration record of one native tool: the name the
    model sees beside the family it belongs to and the source it was read from.

type ToolResources struct {
	// Has unexported fields.
}
    ToolResources aggregates the registered native tools of one agent behind the
    tool-set slot of its effective binding: the registration records of every
    tool that entered the request beside the skill load state those tools write
    back, and the tool sets whose Close one resource lease governs.

    The skill load view is fixed per request boundary: the first load of one
    skill in a request reads and fixes the body, the loads that follow in the
    same request reuse that fixed view, and the request after it reads anew.

func NewToolResources(name string, sets ...trpctool.ToolSet) *ToolResources
    NewToolResources returns the tool resources of one agent over the tool sets
    whose Close one resource lease governs. A nil set is skipped: it carries
    nothing to close.

func (r *ToolResources) Attach(sets ...trpctool.ToolSet)
    Attach registers tool sets beside the resources: their tools stay wherever
    the caller registered them, while their Close runs with these resources.

func (r *ToolResources) Close() error
    Close closes every tool set these resources hold in reverse registration
    order and once each, joining whatever refuses into the returned cause.
    A second close reports nothing left to close instead of closing twice.

func (r *ToolResources) FixateSkillLoad(requestID, agent, name string, read func(string) (SkillLoad, error)) (SkillLoad, error)
    FixateSkillLoad fixes one skill load at the named request boundary:
    the first load of that skill in one request reads the body through the given
    read and keeps it as that request's fixed view, the loads that follow in the
    same request answer from that view without a second read, and the request
    after it reads anew — so a file rewritten mid-request is never spliced into
    the request under way. Whichever way the load ends, its state is recorded
    on these resources: a successful load carries the fixed body and its content
    version, and a refused one carries the reason it refused by.

    An empty request boundary fixes nothing: the read runs and the state is
    recorded, but no view is kept for a later call to answer from.

func (r *ToolResources) Name() string
    Name reports the name identifying these tool resources.

func (r *ToolResources) Register(kind ToolKind, source string, tools ...trpctool.Tool)
    Register records the given native tools as belonging to one family and makes
    them the tools the request carries. A nil tool is skipped.

func (r *ToolResources) Resources() []ToolResource
    Resources reports the registration records in registration order.

func (r *ToolResources) SetVisible(selection VisibleSelection)
    SetVisible narrows the face these resources expose from the next request
    boundary on, or opens it again when the selection carries no list: the
    binding is never republished, so a tool that becomes visible in one boundary
    is visible to the request the next boundary assembles. The host and the
    plugins that guard one agent call this; the request's tools, the environment
    block and the capture view all read the narrowed face.

func (r *ToolResources) SkillLoad(name string) (SkillLoad, bool)
    SkillLoad reports the load state one skill left in the state owner and
    whether any load of it was recorded.

func (r *ToolResources) SkillLoads() []SkillLoad
    SkillLoads reports every recorded skill load state in skill-name order.

func (r *ToolResources) Tools(context.Context) []trpctool.Tool
    Tools reports the registered native tools of these resources in registration
    order.

func (r *ToolResources) Visible() VisibleSelection
    Visible reports the face these resources narrow to the request boundary:
    the zero selection keeps the full configured face.

type VisibleSelection struct {
	// Tools names the visible tool subset; nil keeps every configured tool.
	Tools []string
	// MCP names the visible MCP reference subset by reference name; nil keeps
	// every configured reference.
	MCP []string
	// Skills names the visible skill subset; nil keeps every visible skill.
	Skills []string
}
    VisibleSelection narrows the face one agent may see from the next
    request boundary on: the lists name the subset of the configured tools,
    MCP references and skills, and a nil list keeps the full configured face
    for that class. The zero selection is the full face, which is the default a
    declaration that narrows nothing carries.

type WorkSeat struct {
	// Address is the explicit address of the site the entry sits at.
	Address event.Address
	// Instance is the runtime instance that owns that site.
	Instance event.InstanceID
	// AcceptSeq is the acceptance sequence the entry took at its site.
	AcceptSeq AcceptSeq
	// Notice is the stable identity of the notification the entry accepted.
	Notice task.Notice
	// Claim is the claim state the entry stands at.
	Claim ClaimState
}
    WorkSeat is one input the mailbox still owes a decision for: the site it
    sits at, the acceptance sequence it took there, and the notification it
    accepted beside the claim an executor may hold it under. A seat is the one
    account a driven turn is started from, so the question whether work waits is
    answered in one place.
