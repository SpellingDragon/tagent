package delivery // import "github.com/SpellingDragon/tagent/runtime/delivery"

CONSTANTS

const BackoffUnit = time.Second
    BackoffUnit is the base retry delay unit before exponential shift.

const CheckpointSliceName = "delivery"
    CheckpointSliceName is the state slice key storing unsettled delivery
    obligations and retry attempts.

const DelayedNoticeManual = "上一条回复的发送遇到阻碍，已转人工处置。"
    DelayedNoticeManual announces a manually held obligation when a turn ends
    without new output.

const DelayedNoticeRetrying = "上一条回复的发送正在重试，稍后会自动补送。"
    DelayedNoticeRetrying announces an in-progress automatic redelivery when a
    turn ends without new output.

const FactPrefix = deliveryFactPrefix
    FactPrefix exports the settlement key prefix for callers outside
    runtime/delivery.

const FailureNoticeMaxBytes = 2 << 10
    FailureNoticeMaxBytes caps outbound failure notice text before UTF-8 rune
    boundary truncation.

const FailureNoticeSummary = "failure-notice"
    FailureNoticeSummary prefixes the event summary recorded on a failure notice
    feedback fact.

const FailureNoticeTruncated = "（已截断）"
    FailureNoticeTruncated marks a failure notice shortened at
    FailureNoticeMaxBytes.

const FreshPrefix = hostDeliveryFreshPrefix
    FreshPrefix exports the fresh assistant obligation identity prefix.

const MetaAction = event.MetaPrefix + "delivery_action"
    MetaAction stores an optional settlement action annotation.

const MetaBody = event.MetaPrefix + "delivery_body"
    MetaBody stores the outbound content on unsettled or headless-retired
    settlement facts.

const MetaHeldAt = event.MetaPrefix + "delivery_held_at"
    MetaHeldAt stores the RFC3339Nano hold timestamp on a settlement fact.

const MetaIdentity = event.MetaPrefix + "delivery_identity"
    MetaIdentity stores the obligation identity on a settlement fact.

const MetaLineage = event.MetaPrefix + "delivery_lineage"
    MetaLineage stores the trigger lineage on a settlement or declared output
    fact.

const MetaMigrated = event.MetaPrefix + "delivery_migrated_record"
    MetaMigrated stores the source prior KV key on a migrated settlement fact.

const MetaOwed = event.MetaPrefix + "delivery_owed"
    MetaOwed marks an agent output fact that declares a delivery obligation.

const MetaReason = event.MetaPrefix + "delivery_reason"
    MetaReason stores the hold reason on a held settlement fact.

const MetaState = event.MetaPrefix + "delivery_state"
    MetaState stores the state token on a settlement fact.

const MetaTargetAgent = event.MetaPrefix + "delivery_target_agent"
    MetaTargetAgent stores the target agent id on a settlement or declared
    output fact.

const MetaTargetSession = event.MetaPrefix + "delivery_target_session"
    MetaTargetSession stores the target session id on a settlement or declared
    output fact.

const OutcomeHeld = 1
    OutcomeHeld reports an obligation parked for review or policy hold.

const OutcomeRefused = 2
    OutcomeRefused reports an obligation refused by sender absence or channel
    error.

const OutcomeSent = 0
    OutcomeSent reports an obligation delivered to the outbound channel.

const ReasonApproval = "approval"
    ReasonApproval names a hold awaiting manual approval.

const ReasonRetryExhausted = "retry-exhausted"
    ReasonRetryExhausted names a hold that exhausted RetryLimit automatic
    attempts.

const ReasonRetrying = "retrying"
    ReasonRetrying names a hold scheduled for automatic redrive.

const ReasonUnknown = "unknown"
    ReasonUnknown names a hold caused by a non-retryable or unclassified send
    error.

const RetiredRecordPrefix = hostDeliveryPrefix
    RetiredRecordPrefix exports the prior KV delivery record scan prefix.

const RetiredStatusHeadless = "headless"
    RetiredStatusHeadless names the prior KV status mapped to
    StateHeadlessRetired.

const RetiredStatusHeld = "held"
    RetiredStatusHeld names the prior KV status mapped to held.approval.

const RetiredStatusOwed = "owed"
    RetiredStatusOwed names the prior KV status mapped to StateOwed.

const RetiredStatusRefused = "refused"
    RetiredStatusRefused names the prior KV status mapped to StateRefused.

const RetiredStatusRetry = "retry"
    RetiredStatusRetry names the prior KV status mapped to held.retry-exhausted.

const RetiredStatusSent = "sent"
    RetiredStatusSent names the prior KV status mapped to StateSent.

const RetryLimit = 3
    RetryLimit is the maximum number of automatic redrive attempts before
    retry-exhausted hold.

const RetryPrefix = deliveryRetryPrefix
    RetryPrefix exports the retry attempt state prefix.

const SettlementSummary = "delivery settlement"
    SettlementSummary is the event summary recorded on every committed
    settlement fact.

const SettlementType = "delivery.settlement"
    SettlementType names the committed fact type recording delivery obligation
    transitions.

const StateHeadlessRetired = "headless-retired"
    StateHeadlessRetired names an obligation retired without send on a headless
    address.

const StateHeld = "held"
    StateHeld names the base prefix of obligations parked for manual review or
    retry.

const StateOwed = "owed"
    StateOwed names an obligation declared on the chain before a terminal send
    or hold.

const StateRefused = "refused"
    StateRefused names an obligation explicitly refused by review or operator
    action.

const StateSent = "sent"
    StateSent names an obligation whose outbound send and receipt succeeded.

VARIABLES

var ErrDeliveryNotFound = errors.New("tagent: no held delivery names that identity")
    ErrDeliveryNotFound reports an approval or refusal naming no held
    obligation.

FUNCTIONS

func AcceptTarget(target event.Address, bindings []event.Address) (event.Address, string)
    AcceptTarget resolves a session-only target address against established
    session bindings or explains refusal.

func ApproveHeld(
	ctx context.Context,
	id string,
	d plugin.Delivery,
	heldAt time.Time,
	missingSenderErr error,
	ports interface {
		HasSender() bool
		Send(context.Context, event.Address, string) error
		ScheduleRedrive(context.Context, string, plugin.Delivery)
		Settle(context.Context, string, plugin.Delivery) error
		RestoreHeld(context.Context, string, plugin.Delivery, time.Time, string) error
		Infof(string, ...any)
	},
) error
    ApproveHeld sends one operator-approved held obligation and settles it or
    restores its held record on failure.

func BackoffWait(unit time.Duration, attempt int) time.Duration
    BackoffWait computes the exponential retry wait for zero-based attempt using
    unit (defaulting to BackoffUnit).

func BuildFailureFeedbackEvent(turn agent.Turn, maxSummaryRunes int, now time.Time) event.Event
    BuildFailureFeedbackEvent constructs the session feedback fact recorded for
    a failed turn with no output.

func BuildRefusalFeedbackEvent(id string, d plugin.Delivery, now time.Time) event.Event
    BuildRefusalFeedbackEvent constructs the session feedback fact recorded when
    an operator refuses a held delivery.

func BuildRetryAttemptEvent(target event.Address, identity string, attempt int, d plugin.Delivery, now time.Time) event.Event
    BuildRetryAttemptEvent constructs the settlement fact recording one
    automatic retry attempt.

func BuildSettlementEvent(
	target event.Address,
	identity, state string,
	d plugin.Delivery,
	heldAt time.Time,
	extra map[string]string,
	now time.Time,
) (event.Event, error)
    BuildSettlementEvent constructs a committed delivery.settlement fact for
    target.

func DelayedNoticeText(reason string) string
    DelayedNoticeText returns the user-facing delay notice matching a hold
    reason.

func DeliverFreshTurn(
	ctx context.Context,
	addr event.Address,
	lineage string,
	turn agent.Turn,
	facts []event.Event,
	deliversAt bool,
	ports interface {
		HasSender() bool
		Known(context.Context, event.SessionID, string) (bool, error)
		RetireHeadless(context.Context, event.Address, string, plugin.Delivery)
		NoteFailure(context.Context, event.Address, agent.Turn)
		DeliverOne(context.Context, plugin.Delivery)
		HeldReasonAt(event.Address) (string, bool)
		Claim(string) bool
		Release(string)
		DeliverObligation(context.Context, string, plugin.Delivery) (int, string)
		Infof(string, ...any)
		Warnf(string, ...any)
		Debugf(string, ...any)
	},
)
    DeliverFreshTurn dispatches newly generated assistant bodies, headless
    retirements, failure notices, or delayed notices.

func ExecuteObligation(
	ctx context.Context,
	obligation string,
	d plugin.Delivery,
	ruler plugin.DeliveryRuler,
	ports interface {
		HasSender() bool
		Send(context.Context, event.Address, string) error
		Hold(context.Context, string, plugin.Delivery, string, string) (string, error)
		ScheduleRedrive(context.Context, string, plugin.Delivery)
		Settle(context.Context, string, plugin.Delivery) error
		Warnf(string, ...any)
	},
) (int, string)
    ExecuteObligation evaluates policy review, sends d through ports, and
    records hold/retry/settlement receipts.

func FailureNoticeSummaryOf(cause string, maxRunes int) string
    FailureNoticeSummaryOf formats a single-line bounded event summary for a
    turn failure cause.

func FailureNoticeText(cause string) string
    FailureNoticeText trims and bounds a turn failure cause to
    FailureNoticeMaxBytes on a UTF-8 boundary.

func FailureStateOf(err error) (string, bool)
    FailureStateOf classifies an outbound send error into its held state token
    and whether automatic retry applies.

func FireRedrive(
	ctx context.Context,
	identity string,
	d plugin.Delivery,
	attempt int,
	ports interface {
		StateOf(event.SessionID, string) (string, bool)
		Send(context.Context, event.Address, string) error
		Settle(context.Context, string, plugin.Delivery) error
		WriteState(context.Context, string, plugin.Delivery, string, time.Time) error
		ParkHeld(string, plugin.Delivery, time.Time)
		WriteAttempt(context.Context, event.Address, string, int, plugin.Delivery) error
		Enqueue(string, plugin.Delivery, int)
		Warnf(string, ...any)
		Infof(string, ...any)
	},
)
    FireRedrive executes one due retry attempt, settling on success or
    advancing/exhausting the retry state on failure.

func FreshObligationID(factKey event.EventID) (string, bool)
    FreshObligationID formats the deterministic obligation identity of a fresh
    assistant output fact.

func GeneratedBodies(facts []event.Event, invocation event.InvocationID) ([]event.EventID, []string)
    GeneratedBodies collects deduplicated assistant output fact keys and texts
    linked to invocation.

func HandoffSettled(
	ctx context.Context,
	addr event.Address,
	invocation event.InvocationID,
	facts []event.Event,
	deliversAt bool,
	restoredAccount bool,
	ports interface {
		Known(context.Context, event.SessionID, string) (bool, error)
		StateOf(event.SessionID, string) (string, bool)
		SettledOnChain(context.Context, string) (string, bool, error)
		RetireHeadless(context.Context, event.Address, string, plugin.Delivery)
		Claim(string) bool
		Release(string)
		DeliverObligation(context.Context, string, plugin.Delivery) (int, string)
		Warnf(string, ...any)
		Debugf(string, ...any)
	},
) error
    HandoffSettled dispatches or retires settled background task bodies for
    invocation.

func HeldReasonOf(state string) (string, bool)
    HeldReasonOf extracts the hold reason from a compound held state token.

func HeldSeqOf(id string) uint64
    HeldSeqOf parses the numeric sequence suffix of a host-minted delivery-<N>
    obligation identity.

func HeldStateOf(reason string) string
    HeldStateOf formats the compound held state token for reason.

func IdentityOfSettlementKey(key event.EventID) (string, string, bool)
    IdentityOfSettlementKey splits a settlement event key into obligation
    identity and state suffix.

func LineageOf(triggerSource string) string
    LineageOf normalizes triggerSource into a non-empty delivery lineage label.

func LookupSettlementFact(
	ctx context.Context,
	key event.EventID,
	missingErr error,
	live func(event.EventID) (event.Event, bool),
	committed func(context.Context, event.EventID) (event.Event, error),
) (event.Event, bool, error)
    LookupSettlementFact resolves key from live memory first and falls back to
    committed storage.

func NewHost(ports deliveryPorts) interface {
	HeldDeliveries() []HeldDelivery
	Approve(context.Context, string, interface {
		Send(context.Context, event.Address, string) error
	}) error
	Refuse(context.Context, string) error
	DeliverObligation(context.Context, string, interface {
		Send(context.Context, event.Address, string) error
	}, plugin.Delivery) (int, string)
	DeliverFresh(context.Context, event.Address, string, agent.Turn, interface {
		Send(context.Context, event.Address, string) error
	})
	HandoffSettled(context.Context, event.Address, event.InvocationID) error
	PendingAt(event.Address) bool
	DeliveryKnown(context.Context, event.SessionID, string) (bool, error)
	StateOf(event.SessionID, string) (string, bool)
	Parked(string) (plugin.Delivery, time.Time, bool)
	SettlementStateOf(context.Context, string) (event.Event, string, plugin.Delivery, time.Time, bool, error)
	SettlementFactOf(context.Context, event.EventID) (event.Event, bool, error)
	SettledOnChain(context.Context, string) (string, bool, error)
	WriteDeliverySettlement(context.Context, event.Address, string, string, plugin.Delivery, time.Time, map[string]string) error
	WriteDeliveryRetryAttempt(context.Context, event.Address, string, int, plugin.Delivery) error
	HoldObligation(context.Context, string, plugin.Delivery, string) (string, error)
	MintHeldIdentity() string
	NoteDeliveryState(event.SessionID, string, string)
	ParkHeld(string, plugin.Delivery, time.Time)
	DropHeld(event.SessionID, string)
	Reduce(context.Context, event.Event) error
	DeclareObligation(event.Event)
	RestoreUnconsumed(context.Context) error
	RestorePending(context.Context) error
	RestoreEventified(context.Context) error
	ReplayFacts(context.Context) (map[string]int, error)
	MarshalSlice(event.Address) ([]byte, error)
	RestoreSlice([]byte) error
	ScheduleRetry(string, plugin.Delivery, int)
	CancelRetry(string)
	StopRetries()
	VisitAccounts(func(session event.SessionID, kind, id, state string, d plugin.Delivery, heldAt time.Time)) uint64
	VisitRetries(func(id string, d plugin.Delivery, attempt int, due time.Time)) uint64
	MetaSnapshot() (uint64, bool)
	Obligations(func(identity, state string, d plugin.Delivery, heldAt time.Time))
}
    NewHost constructs the delivery domain host owning obligation accounts,
    retry state, and slice serialization.

func NewestSettlement(
	ctx context.Context,
	identity string,
	lookup func(context.Context, event.EventID) (event.Event, bool, error),
) (event.Event, string, plugin.Delivery, time.Time, bool, error)
    NewestSettlement scans all candidate settlement states of identity and
    returns the newest committed settlement.

func NextDueWait(dues []time.Time, now time.Time) (time.Duration, bool)
    NextDueWait returns the shortest remaining wait across due timestamps
    relative to now.

func OwnedBy(target, addr event.Address) bool
    OwnedBy reports whether target belongs to the session (and optional agent)
    filter addr.

func ParseDeclaredObligation(evt event.Event) (string, plugin.Delivery, bool)
    ParseDeclaredObligation extracts an owed delivery declaration from an agent
    output fact.

func ParseSettlement(evt event.Event) (string, string, plugin.Delivery, time.Time, bool)
    ParseSettlement extracts non-retry settlement metadata and payload from evt.

func RecordRetryFailure(
	ctx context.Context,
	identity string,
	d plugin.Delivery,
	attempt int,
	sendErr error,
	ports interface {
		WriteState(context.Context, string, plugin.Delivery, string, time.Time) error
		ParkHeld(string, plugin.Delivery, time.Time)
		WriteAttempt(context.Context, event.Address, string, int, plugin.Delivery) error
		Enqueue(string, plugin.Delivery, int)
		Warnf(string, ...any)
		Infof(string, ...any)
	},
)
    RecordRetryFailure records a failed redrive attempt and either schedules
    attempt+1 or parks the obligation terminally.

func RecordedRetryAttempt(
	ctx context.Context,
	identity string,
	lookup func(context.Context, event.EventID) (event.Event, bool, error),
) (int, error)
    RecordedRetryAttempt finds the highest recorded retry attempt index for
    identity below RetryLimit.

func RefuseHeld(
	ctx context.Context,
	id string,
	d plugin.Delivery,
	heldAt time.Time,
	ports interface {
		WriteState(context.Context, string, plugin.Delivery, string, time.Time) error
		CancelRedrive(string)
		NoteRefusal(context.Context, string, plugin.Delivery) error
		RestoreHeld(context.Context, string, plugin.Delivery, time.Time, string) error
		Infof(string, ...any)
	},
) error
    RefuseHeld commits a refused settlement and feedback fact for one
    operator-refused held obligation.

func RetryAttemptOf(evt event.Event) (string, int, bool)
    RetryAttemptOf decodes the obligation identity and attempt index from a
    retry settlement fact.

func RetryState(attempt int) string
    RetryState formats the state token of zero-based retry attempt.

func RunRetryLoop(
	wake <-chan struct{},
	stop <-chan struct{},
	hostDone func() <-chan struct{},
	nextWait func() (time.Duration, bool),
	deliverDue func(),
)
    RunRetryLoop drives the timer-based retry dispatch loop until stop or
    hostDone closes.

func ScheduleRedrive(
	ctx context.Context,
	identity string,
	d plugin.Delivery,
	ports interface {
		RecordedAttempt(context.Context, string) (int, error)
		WriteAttempt(context.Context, event.Address, string, int, plugin.Delivery) error
		Enqueue(string, plugin.Delivery, int)
		Warnf(string, ...any)
		Infof(string, ...any)
	},
)
    ScheduleRedrive records the next retry attempt fact when below RetryLimit
    and enqueues the timer entry.

func SessionMaterialFromPayload(payload []byte) (state.SessionMaterial, error)
    SessionMaterialFromPayload wraps a non-empty session delivery slice payload
    with its required settlement fact keys.

func SettledOnChain(
	ctx context.Context,
	identity string,
	lookup func(context.Context, event.EventID) (event.Event, bool, error),
) (string, bool, error)
    SettledOnChain checks whether identity already holds a terminal settlement
    fact on the chain.

func SettlementKey(identity, state string) event.EventID
    SettlementKey formats the deterministic event key of identity at state.

func SettlementLine(identity, state string, d plugin.Delivery) string
    SettlementLine renders the human-readable projection content line of a
    settlement fact.

func SettlementStateOfRetired(status string) (string, bool)
    SettlementStateOfRetired maps a prior KV delivery record status to its live
    settlement state.

func SettlementStates() []string
    SettlementStates returns the ordered set of non-retry settlement state
    tokens.

func StateKeepsBody(state string) bool
    StateKeepsBody reports whether settlement facts in state persist outbound
    message text.

func StateSettled(state string) bool
    StateSettled reports whether state is a terminal delivery state.

func StateUnsettled(state string) bool
    StateUnsettled reports whether state represents an obligation not yet
    terminally settled.

TYPES

type HeldDelivery struct {
	// ID is the stable obligation identity across attempts and restarts.
	ID string
	// Delivery is the outbound payload, lineage, and target address.
	Delivery plugin.Delivery
	// HeldAt is the timestamp when the obligation entered the held table.
	HeldAt time.Time
}
    HeldDelivery describes one obligation currently parked for operator review
    or retry.
