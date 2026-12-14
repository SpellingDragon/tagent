package checkpoint // import "github.com/SpellingDragon/tagent/runtime/checkpoint"

CONSTANTS

const QuietPointKeyPrefix = quietPointKeyPrefix
    QuietPointKeyPrefix exports the quiet-point KV key prefix.

const SliceCompress = "compress"
    SliceCompress names the unanswered compression judgment checkpoint slice.

const SliceDelivery = "delivery"
    SliceDelivery names the outbound delivery obligation checkpoint slice.

const SliceGovernance = "governance"
    SliceGovernance names the governance and approval attention checkpoint
    slice.

const SliceInputs = "inputs"
    SliceInputs names the pending round input checkpoint slice.

const SliceProjection = "projection"
    SliceProjection names the session replay projection checkpoint slice.

const SliceTasks = "tasks"
    SliceTasks names the task registry and settlement receipt checkpoint slice.

VARIABLES

var ErrRequiredFactUnstated = errors.New("assembly: the checkpoint names a required fact the chain no longer holds")
    ErrRequiredFactUnstated reports a slice-required fact absent from durable
    storage on restore.

var ErrSurvivorUnstated = errors.New("assembly: the checkpoint names a survivor the chain states no entry for")
    ErrSurvivorUnstated reports a projection survivor missing both chain body
    and carried fold text.

var ErrUnreadable = errors.New("assembly: the checkpoint fact states no readable checkpoint")
    ErrUnreadable reports a checkpoint fact whose payload fails decoding or
    verification.

FUNCTIONS

func ApprovalSeatOptions(seated bool) []approval.ApprovalOption
    ApprovalSeatOptions returns the approval seat option slice when seated is
    enabled.

func CheckpointEvent(cp event.Checkpoint, owner event.Address) event.Event
    CheckpointEvent formats a checkpoint value into its durable committed event
    representation.

func CopyOffset(offset event.CheckpointOffset) event.CheckpointOffset
    CopyOffset clones a partition-to-sequence checkpoint watermark map.

func DecodeAnchorProduct(
	ctx context.Context,
	key event.EventID,
	partition int,
	session event.SessionID,
	fetch func(context.Context, event.EventID, int) (ledger.StoredEvent, bool, error),
	decodeProduct func(event.Event) (event.CompressProduct, bool),
	warnf func(string, ...any),
) (event.Event, event.CompressProduct, []replay.ProjectionEntry, int, bool, error)
    DecodeAnchorProduct fetches and decodes a fold product anchor fact along
    with its survivor entries.

func DecodeFrameworkCheckpoint(ctx context.Context, tier *ledger.Tier, key event.EventID, partition int) (event.Event, event.Checkpoint, error)
    DecodeFrameworkCheckpoint reads, decodes, and verifies a framework
    checkpoint fact in framework scope.

func DecodeSessionCheckpoint(ctx context.Context, tier *ledger.Tier, rangeKey string, key event.EventID, partition int) (event.Event, event.Checkpoint, error)
    DecodeSessionCheckpoint reads, decodes, and verifies a session checkpoint
    fact from rangeKey or partition storage.

func DiscoverFilteredBootCuts(
	ctx context.Context,
	tier *ledger.Tier,
	noteFilter func(dormant map[string]bool, active []string, slotRanges map[int]map[event.SessionID]string),
	yieldSession func(partition int, session event.SessionID, key event.EventID, seq int64, rangeKey string),
) (event.EventID, int, int64, bool, error)
    DiscoverFilteredBootCuts locates the newest framework cut in framework scope
    and filters unopened dormant session ranges by byte watermarks, falling back
    to full cut discovery when watermarks are absent.

func DiscoverNewestCuts(
	ctx context.Context,
	tier *ledger.Tier,
	yieldSession func(partition int, session event.SessionID, key event.EventID, seq int64),
) (event.EventID, int, int64, bool, error)
    DiscoverNewestCuts scans hot indexes for the newest framework cut and any
    session cuts strictly newer than it.

func EachCommittedEvent(ctx context.Context, tier *ledger.Tier, visit func(ledger.StoredEvent) error) error
    EachCommittedEvent visits every stored event across tier segments in commit
    order.

func EventRecordOf(evt event.Event, agent event.AgentID) (memory.EventRecord, bool)
    EventRecordOf converts a non-compression committed event owned by agent into
    its indexed EventRecord shape.

func FileClosing(
	ctx context.Context,
	budget time.Time,
	file func(context.Context) (event.EventID, bool, error),
	warnf func(string, ...any),
) error
    FileClosing files a closing framework checkpoint within budget, treating
    deadline expiry as non-fatal degradation.

func FilterInputsSessionPayload(payload []byte) ([]byte, error)
    FilterInputsSessionPayload returns nil when payload encodes zero pending
    input sessions.

func FilterProjectionSessionPayload(payload []byte) ([]byte, error)
    FilterProjectionSessionPayload returns nil when payload carries zero
    projection sessions.

func FinalRoundRequestEvent(addr event.Address, request event.FinalRoundRequest, at time.Time) event.Event
    FinalRoundRequestEvent encodes a final-round budget judgment into its
    durable committed event shape.

func FinalRoundSegmentOf(
	factOrder []event.EventID,
	facts map[event.EventID]event.Event,
	addr event.Address,
	agentOf func(event.Event) event.AgentID,
	sessionOf func(event.Event) event.SessionID,
) (agent.FinalRoundSegment, bool)
    FinalRoundSegmentOf scans facts newest-first past the latest agent_output to
    measure the in-flight range rounds and start time.

func FullReplay(
	ctx context.Context,
	tier *ledger.Tier,
	ports interface {
		SeedFact(context.Context, event.Event) error
		AddressOf(event.Event) event.Address
		AgentOf(event.Event) event.AgentID
		DecodeProduct(event.Event) (event.CompressProduct, bool)
		NoteProduct(event.CompressProduct)
		MapEntry(event.Event) (replay.ProjectionEntry, bool)
		FoldEntry(context.Context, event.Address, event.AgentID, replay.ProjectionEntry)
		Warnf(string, ...any)
	},
) (map[event.Address][]event.CompressProduct, map[int]int64, int, error)
    FullReplay scans every committed event in tier in commit order, seeding
    facts and rebuilding per-session projections.

func HydrateSurvivorEntries(
	ctx context.Context,
	projection *replay.ReplayProjection,
	survivors []replay.ProjectionEntry,
	folded map[event.EventID]event.Event,
	mapEntry func(event.Event) (replay.ProjectionEntry, bool),
) error
    HydrateSurvivorEntries appends restored survivor entries to projection from
    decoded chain facts or carried fold text.

func InputsSessionMaterial(payload []byte) (state.SessionMaterial, error)
    InputsSessionMaterial wraps a non-empty pending inputs slice payload with
    its required input fact keys.

func IsFallbackSlice(name string) bool
    IsFallbackSlice reports whether slice name has a built-in cold-boot fallback
    reader when omitted from a cut.

func MarshalInputsPayload(
	ctx context.Context,
	addresses []event.Address,
	skip func(event.Address) bool,
	instanceOf func(event.Address) event.InstanceID,
	factsOf func(event.Address) []event.Event,
) ([]byte, error)
    MarshalInputsPayload serializes pending round inputs across non-skipped
    session addresses.

func MarshalProjectionPayload(
	tier *ledger.Tier,
	includeWatermarks bool,
	addresses []event.Address,
	sessionOf func(event.Address) (int, []replay.ProjectionEntry, bool),
) ([]byte, error)
    MarshalProjectionPayload serializes projection survivors across addresses
    and attaches range watermarks when requested.

func PastCut(offset event.CheckpointOffset, partition int, seq int64) bool
    PastCut reports whether (partition, seq) landed strictly after offset's
    recorded watermark.

func ProjectionSessionMaterial(payload []byte) (state.SessionMaterial, error)
    ProjectionSessionMaterial wraps a non-empty projection slice payload with
    its required chain survivor keys.

func QuietPointBoundsAccount(ctx context.Context, tier *ledger.Tier, marker string) (bool, error)
    QuietPointBoundsAccount verifies that the checkpoint fact named by marker
    was durably committed in framework scope.

func QuietPointCut(marker string) (int, event.EventID, bool)
    QuietPointCut parses a quiet-point marker key into its partition and
    expected checkpoint event key.

func QuietPointKey(partition int, seq int64) string
    QuietPointKey formats the commit-order marker key of partition and seq.

func ReplayFallbackSlot(
	ctx context.Context,
	keys []event.EventID,
	seqs []int64,
	replayKey func(context.Context, event.EventID) (event.CompressProduct, bool, event.AgentID, error),
) ([]event.CompressProduct, event.AgentID, error)
    ReplayFallbackSlot replays all indexed events of one slot in ascending
    sequence order when no cut or anchor applies.

func ReplaySlotTail(
	ctx context.Context,
	refKeys []event.EventID,
	refSeqs []int64,
	boundary int64,
	skip event.EventID,
	replayKey func(context.Context, event.EventID) (event.CompressProduct, bool, error),
) ([]event.CompressProduct, error)
    ReplaySlotTail replays slot events strictly past boundary in ascending
    sequence order and collects restored fold products.

func RestoreSlotSurvivors(
	ctx context.Context,
	projection *replay.ReplayProjection,
	survivors []replay.ProjectionEntry,
	fetch func(context.Context, event.EventID) (ledger.StoredEvent, bool, error),
	seedFact func(context.Context, event.Event) error,
	mapEntry func(event.Event) (replay.ProjectionEntry, bool),
) (int64, int, error)
    RestoreSlotSurvivors decodes available survivor bodies from storage,
    seeds them, and hydrates projection entries.

func RestoreTasksSlice(ctx context.Context, registry *task.MemoryRegistry, receipts task.SettleAccount, payload []byte) error
    RestoreTasksSlice restores task registry state from payload and binds its
    chain source when available.

func ScanChainTail(
	ctx context.Context,
	tier *ledger.Tier,
	addr event.Address,
	readInScope func(context.Context, durable.Scope, int, event.EventID) (event.Event, error),
) ([]event.Event, bool, error)
    ScanChainTail walks the hot index of addr newest-first until the most recent
    agent output, returning tail round inputs.

func SeatGovernanceSlice(
	ctx context.Context,
	tier *ledger.Tier,
	registry *state.StateRegistry,
	register func(state.Stateful) (func() error, error),
	seat interface {
		state.Stateful
		Bind(context.Context, durable.FactLog) error
	},
) error
    SeatGovernanceSlice registers the governance state seat, triggers empty
    restore when unstated, and binds framework durable facts.

func SeatOmittedSlotFacts(
	ctx context.Context,
	survivorKeys []event.EventID,
	refKeys []event.EventID,
	refSeqs []int64,
	boundary int64,
	seedAt func(context.Context, event.EventID) (event.Event, error),
) error
    SeatOmittedSlotFacts seeds non-checkpoint slot facts at or below boundary
    that were omitted from survivorKeys.

func SeatTasksRestore(
	ctx context.Context,
	sliceName string,
	account *state.DurableCommit,
	slices []event.CheckpointSlice,
	readTail func(context.Context) (map[string]struct{}, error),
	infof func(string, ...any),
) error
    SeatTasksRestore seats the durable task commit account from stated
    checkpoint slices and tail fact keys.

func SeedConfigFacts(
	ctx context.Context,
	keys []event.EventID,
	partitions []int,
	fetch func(context.Context, event.EventID, int) (ledger.StoredEvent, bool, error),
	seedFact func(context.Context, event.Event) error,
) (int, error)
    SeedConfigFacts decodes and seeds non-session configuration facts in commit
    order.

func SeedSlotAnchor(
	ctx context.Context,
	projection *replay.ReplayProjection,
	survivors []replay.ProjectionEntry,
	positions map[event.EventID]int64,
	refKeys []event.EventID,
	refSeqs []int64,
	seamBoundary, anchorBoundary int64,
	skip event.EventID,
	seedAt func(context.Context, event.EventID) (event.Event, error),
	mapEntry func(event.Event) (replay.ProjectionEntry, bool),
) error
    SeedSlotAnchor seeds survivor and gap facts in commit sequence order and
    hydrates projection entries.

func SelectOwner(activeAddrs, dormantAddrs []event.Address) event.Address
    SelectOwner returns the lexicographically smallest non-empty agent address
    across active and dormant addresses.

func SnapshotTasksSlice(ctx context.Context, registry *task.MemoryRegistry, receipts task.SettleAccount) ([]byte, error)
    SnapshotTasksSlice captures the task registry checkpoint augmented with
    durable settlement receipts.

func SortAddresses(addresses []event.Address)
    SortAddresses orders addresses lexicographically by AgentID then SessionID.

func StateQuietPoint(ctx context.Context, tier *ledger.Tier, landingMu *sync.Mutex, partition int, seq int64, cut event.EventID) error
    StateQuietPoint records a quiet-point marker in the commit-ordered KV log
    under landingMu.

func SurvivorPositions(
	ctx context.Context,
	keys []event.EventID,
	fetch func(context.Context, event.EventID) (ledger.StoredEvent, bool, error),
) (map[event.EventID]int64, int64, error)
    SurvivorPositions resolves stored sequence positions and the highest
    sequence across survivor keys.

func TailFactKeys(
	ctx context.Context,
	tier *ledger.Tier,
	filtered bool,
	activeRanges []string,
	infof func(string, ...any),
) (map[string]struct{}, error)
    TailFactKeys collects KV keys committed after the newest verified framework
    quiet-point marker.

func UnansweredChainFacts(
	ctx context.Context,
	tier *ledger.Tier,
	addr event.Address,
	dormant bool,
	restoredInputs []event.Event,
	sessionFacts []event.Event,
	readInScope func(context.Context, durable.Scope, int, event.EventID) (event.Event, error),
) ([]event.Event, error)
    UnansweredChainFacts merges restored input facts, resident session facts,
    and hot-index tail facts for addr.

func UnmarshalInputsPayload(
	ctx context.Context,
	payload []byte,
	verifyFact func(context.Context, event.EventID) error,
	yield func(addr event.Address, instance event.InstanceID, key event.EventID),
) error
    UnmarshalInputsPayload decodes and verifies pending round inputs against
    durable storage.

func UnmarshalProjectionPayload(
	payload []byte,
	yield func(addr event.Address, maxTokens int, entries []replay.ProjectionEntry),
) error
    UnmarshalProjectionPayload decodes and validates a projection slice payload,
    yielding each complete session entry.

TYPES

type Consumer struct {
	// Has unexported fields.
}
    Consumer coordinates global and per-session in-flight commit fences,
    checkpoint cuts, filer lifecycle, and boot restoration state.

func NewFence() *Consumer
    NewFence constructs an idle commit fence and checkpoint state coordinator.

func (c *Consumer) ActivateBootFilter(dormant map[string]bool, active []string, byPart map[int]map[event.SessionID]string)
    ActivateBootFilter records cold-boot dormant range sets, active ranges,
    and known partition+session slots.

func (c *Consumer) AddRestoredInputs(ctx context.Context, payload []byte, verify func(context.Context, event.EventID) error) error
    AddRestoredInputs decodes an inputs slice payload, verifies referenced
    events, and merges unique records.

func (f *Consumer) Await(ctx context.Context) error
    Await blocks until all global in-flight write units drain or ctx cancels.

func (f *Consumer) AwaitSession(ctx context.Context, addr event.Address) error
    AwaitSession blocks until all in-flight writes on addr drain or ctx cancels.

func (c *Consumer) BeginWake(addr event.Address, rangeKey string) (inflight bool, wait <-chan struct{}, needWake bool, maxTokens int, hasSeed bool, seedEntries []replay.ProjectionEntry)
    BeginWake claims or joins in-flight hydration for a dormant session address.

func (c *Consumer) BootActiveRanges() []string
    BootActiveRanges returns a copy of non-dormant session ranges discovered on
    boot.

func (c *Consumer) CheckpointCut(slice string) event.CheckpointOffset
    CheckpointCut returns a copy of the framework checkpoint watermark when
    slice participated.

func (c *Consumer) CopyLandedOffsets(dst map[int]int64)
    CopyLandedOffsets raises each partition entry in dst to at least the
    restored framework offset.

func (c *Consumer) DormantAddresses() []event.Address
    DormantAddresses returns all currently dormant session addresses in
    canonical order.

func (c *Consumer) EndWake(addr event.Address, rangeKey string, wakeErr error)
    EndWake completes an in-flight wake attempt, releasing waiters and clearing
    or recording wakeErr.

func (f *Consumer) Enter()
    Enter records the start of a global in-flight write unit.

func (f *Consumer) EnterSession(addr event.Address)
    EnterSession records the start of an in-flight write unit scoped to addr.

func (c *Consumer) Filed() (event.EventID, event.CheckpointOffset)
    Filed returns the latest recorded framework checkpoint key and watermark
    offset.

func (c *Consumer) FullReplayOnBoot() bool
    FullReplayOnBoot reports whether coverage judgment forced a full chain
    replay at boot.

func (c *Consumer) HasBootFilter() bool
    HasBootFilter reports whether cold-boot dormant range filtering is active.

func (c *Consumer) IsDormantSession(addr event.Address, rangeKey string) bool
    IsDormantSession reports whether addr is registered as a dormant seed or
    belongs to a dormant range.

func (c *Consumer) JudgeCoverage(registeredNames []string) (bool, string)
    JudgeCoverage marks full boot replay when any non-fallback registered slice
    is absent from restored slices.

func (f *Consumer) Leave()
    Leave records the completion of a global in-flight write unit and wakes idle
    waiters at zero.

func (f *Consumer) LeaveSession(addr event.Address)
    LeaveSession records completion of a session-scoped write unit and releases
    idle waiters.

func (c *Consumer) LockCheckpoint()
    LockCheckpoint acquires the framework checkpoint serialization lock.

func (c *Consumer) MatchingDormantAddresses(session event.SessionID) []event.Address
    MatchingDormantAddresses returns dormant addresses targeting sessionID in
    canonical order.

func (c *Consumer) NoteFiled(key event.EventID, offset event.CheckpointOffset, presentSlices []string)
    NoteFiled records the latest framework checkpoint key, watermark offset,
    and slice set.

func (c *Consumer) NoteRestoredSlices(slices []event.CheckpointSlice)
    NoteRestoredSlices records which slice names participated in restored
    checkpoints.

func (c *Consumer) NoteSlotRange(partition int, session event.SessionID, rangeKey string)
    NoteSlotRange records the storage range key backing one partition+session
    slot.

func (c *Consumer) RangeKeyOfSlot(partition int, session event.SessionID) (string, bool)
    RangeKeyOfSlot resolves the recorded storage range key of one
    partition+session slot.

func (c *Consumer) RecordSessionCut(partition int, session event.SessionID, offset event.CheckpointOffset)
    RecordSessionCut records a restored per-session checkpoint offset for a
    partition+session slot.

func (c *Consumer) RegisterCoverageRestore(owner interface {
	RestoreCoverage(context.Context, *ledger.Tier) error
})
    RegisterCoverageRestore appends a slice coverage verification callback.

func (c *Consumer) RegisterRestoreSeat(seat interface {
	SeatRestore(context.Context, []event.CheckpointSlice) error
})
    RegisterRestoreSeat appends a restore seat run ahead of framework slice
    restoration.

func (c *Consumer) RequestSessionCheckpoint(addr event.Address)
    RequestSessionCheckpoint enqueues addr for asynchronous session checkpoint
    filing.

func (c *Consumer) ResetBootReplay()
    ResetBootReplay clears lazy dormant filtering and restored projection seeds
    before a full replay.

func (c *Consumer) RestoreCoverageState(ctx context.Context, tier *ledger.Tier) error
    RestoreCoverageState executes registered coverage restore handlers in
    registration order.

func (c *Consumer) RestoredInputKeys(addr event.Address) []event.EventID
    RestoredInputKeys returns recorded input event keys restored for addr.

func (c *Consumer) SeatRestoreState(ctx context.Context, slices []event.CheckpointSlice) error
    SeatRestoreState executes registered restore seats in registration order.

func (c *Consumer) SelectCheckpointOwner(active []event.Address) event.Address
    SelectCheckpointOwner chooses the checkpoint owner address across active and
    dormant addresses.

func (c *Consumer) SessionCut(partition int, session event.SessionID) (event.CheckpointOffset, bool)
    SessionCut looks up a recorded per-session checkpoint offset for a
    partition+session slot.

func (c *Consumer) StartFiler(ctx context.Context, file func(context.Context, event.Address) error, onErr func(event.Address, error))
    StartFiler launches the asynchronous session checkpoint filer loop once.

func (c *Consumer) StopFiler()
    StopFiler halts any running session checkpoint filer loop and awaits exit.

func (c *Consumer) StoreRestoredSeed(addr event.Address, maxTokens int, entries []replay.ProjectionEntry, rangeKey string)
    StoreRestoredSeed records a decoded session projection seed as either
    dormant or eagerly restored.

func (c *Consumer) TakeRestoredProjection(visit func(addr event.Address, maxTokens int, entries []replay.ProjectionEntry))
    TakeRestoredProjection drains eagerly restored projection seeds and yields
    each one.

func (c *Consumer) UnlockCheckpoint()
    UnlockCheckpoint releases the framework checkpoint serialization lock.

func (c *Consumer) VisitDormantAddresses(visit func(event.Address))
    VisitDormantAddresses invokes visit for each currently dormant address
    snapshot.

func (c *Consumer) VisitDormantProjectionSeeds(live map[event.Address]bool, visit func(addr event.Address, maxTokens int, entries []replay.ProjectionEntry))
    VisitDormantProjectionSeeds yields dormant seeds not shadowed by keys in
    live.

func (c *Consumer) WakeError(addr event.Address) error
    WakeError returns the error recorded for the latest failed wake of addr,
    if any.

type SessionRetention struct {
	// Has unexported fields.
}
    SessionRetention describes the hot-log fact retention set bounded by a
    session's newest checkpoint cut.

func ComputeSessionRetention(
	ctx context.Context,
	tier *ledger.Tier,
	addr event.Address,
	required []event.EventID,
) (SessionRetention, error)
    ComputeSessionRetention builds the retention set of addr from its newest
    session checkpoint cut and required facts.

func (s SessionRetention) Retains(key event.EventID) bool
    Retains reports whether key must remain in the hot session log.
