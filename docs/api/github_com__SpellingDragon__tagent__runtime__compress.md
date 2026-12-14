package compress // import "github.com/SpellingDragon/tagent/runtime/compress"

CONSTANTS

const AgeFoldPluginName = "age-fold"
    AgeFoldPluginName is the stable name the age fold plugin instance answers.

const CheckpointSliceName = "compress"
    CheckpointSliceName is the state slice key storing unanswered compression
    judgments.

const CompressionConsumerName = "compress-consumer"
    CompressionConsumerName is the stable name the compression consumer answers.

const MetaKeyCovered = "compress_covered"
    MetaKeyCovered names the newline-joined covered fact keys carried on a
    compress product fact.

const MetaKeyKey = "compress_key"
    MetaKeyKey names the projection entry key carried on a compress product
    fact.

const MetaKeyProducer = "compress_producer"
    MetaKeyProducer names the producer identifier carried on a compress product
    fact.

const MetaKeyRequest = "compress_request"
    MetaKeyRequest names the judgment request key carried on a compress product
    fact.

const MetaKeySurvivors = "compress_survivors"
    MetaKeySurvivors names the encoded survivor checkpoint carried on a compress
    product fact.

const MetaKeyText = "compress_text"
    MetaKeyText names the folded text carried on a compress product fact.

const ProducerName = "assembly.compress-consumer"
    ProducerName names the mechanism a compress product is filed under on the
    durable chain.

const ProjectionSliceName = "projection"
    ProjectionSliceName is the state slice key storing session projection
    survivors.

const ReplayWindowPluginName = "replay-window"
    ReplayWindowPluginName is the stable name the binding-window observer
    answers.

const SettlementEntryType = "delivery.settlement"
    SettlementEntryType names delivery settlement entries excluded from fold
    volume accounting.

VARIABLES

var ErrNoSummaryModel = errors.New("assembly: the session names no model for a band summary")
    ErrNoSummaryModel reports a band summary asked of a session whose agent
    holds no model.

FUNCTIONS

func AgeFoldMaterial() plugin.Material
    AgeFoldMaterial declares post-commit fact observation with gap recording on
    failure for the age fold plugin.

func BandSummaryInstruction() string
    BandSummaryInstruction returns the system prompt prefix for semantic
    oldest-band compression.

func BandSummaryRequest(material string) *model.Request
    BandSummaryRequest constructs the model request asking for a semantic gist
    over mechanical band reads.

func ConsumerMaterial() plugin.Material
    ConsumerMaterial declares post-commit fact observation with gap recording on
    failure for the compression consumer.

func ExecutePending(
	ctx context.Context,
	addr event.Address,
	requests []event.CompressRequest,
	ports interface {
		WindowFor(event.EventID) (FoldWindow, bool)
		ProjectionOf(context.Context, event.Address) (*replay.ReplayProjection, FoldWindow, bool)
		HoldsProduct(context.Context, event.Address, event.EventID, event.EventID) (bool, error)
		FileProduct(context.Context, event.Address, event.CompressProduct) error
		Strike(event.EventID)
		HasGist() bool
		Gist(context.Context, event.Address, string) (string, error)
		Warnf(string, ...any)
	},
) error
    ExecutePending folds material for unanswered requests of addr and commits
    the resulting products.

func InheritSliceAgents(slices []event.CheckpointSlice, owner event.Address, unreadableErr error) ([]event.CheckpointSlice, error)
    InheritSliceAgents fills missing agent ownership on compression slice
    entries from session owner or projection evidence.

func JudgmentOf(evt event.Event) (event.Address, event.CompressRequest, bool)
    JudgmentOf extracts the session address and compression request from a
    committed request fact.

func MarshalSessionSlice(addr event.Address, filed []event.CompressRequest) ([]byte, error)
    MarshalSessionSlice encodes the unanswered judgments of one addressed
    session chain.

func MarshalSlice(owed map[event.Address][]event.CompressRequest) ([]byte, error)
    MarshalSlice encodes all unanswered judgments across session chains in
    deterministic address order.

func NewConsumer() interface {
	Record(addr event.Address, request event.CompressRequest, window FoldWindow)
	RecordRestored(addr event.Address, request event.CompressRequest)
	NoteProduct(product event.CompressProduct)
	Strike(requestID event.EventID) bool
	StruckNotes() int
	Pending(addr event.Address, yield func(request event.CompressRequest, window FoldWindow, windowed bool))
	Snapshot(yield func(addr event.Address, request event.CompressRequest, window FoldWindow, windowed bool)) (uint64, int)
	MarshalSlice() ([]byte, error)
	MarshalSessionSlice(addr event.Address) ([]byte, error)
	RestoreSlice(payload []byte, unreadableErr error) error
	RestoreCoverage(ctx context.Context, tier *ledger.Tier) (int, int, error)
	Reduce(ctx context.Context, evt event.Event) error
	Execute(ctx context.Context, addr event.Address, ports interface {
		ProjectionOf(context.Context, event.Address) (*replay.ReplayProjection, FoldWindow, bool)
		HoldsProduct(context.Context, event.Address, event.EventID, event.EventID) (bool, error)
		FileProduct(context.Context, event.Address, event.CompressProduct) error
		HasGist() bool
		Gist(context.Context, event.Address, string) (string, error)
		Warnf(string, ...any)
	}) error
}
    NewConsumer constructs a compression judgment host owning pending session
    fold queues and strike accounting.

func ObserveAgeFold(
	ctx context.Context,
	id event.EventID,
	sessions interface {
		SessionOf(ctx context.Context, id event.EventID) (event.Address, bool)
		ProjectionOf(ctx context.Context, addr event.Address) (*replay.ReplayProjection, FoldWindow, bool)
		RequestCheckpoint(ctx context.Context, addr event.Address)
		FileCompressRequest(ctx context.Context, addr event.Address, request event.CompressRequest, window FoldWindow) error
	},
	execute func(ctx context.Context, addr event.Address) error,
) error
    ObserveAgeFold judges the projection owning id when its accounting-free
    volume passes the window threshold.

func ObserveReplayWindowCommit(
	ctx context.Context,
	id event.EventID,
	lookup func(event.EventID) (event.Event, bool),
	refresh func(event.AgentID),
) error
    ObserveReplayWindowCommit refreshes held session windows for an agent when
    id commits a binding configuration change.

func PlanProducts(ctx context.Context, folded *replay.ReplayProjection, window FoldWindow) map[event.EventID]replay.FoldProduct
    PlanProducts maps judgment request identities to the fold products window
    plans over folded.

func ProductEvent(addr event.Address, product event.CompressProduct, at time.Time) event.Event
    ProductEvent encodes one compression product into its committed durable fact
    shape.

func ProductOf(evt event.Event) (event.CompressProduct, bool)
    ProductOf decodes and verifies a committed compression product fact.

func ReadHistoryCoverage(
	ctx context.Context,
	tier *ledger.Tier,
	reduce func(context.Context, event.Event) error,
) (int, error)
    ReadHistoryCoverage replays every committed compression fact from tier in
    commit order when a cut carries no compression slice.

func ReplayWindowMaterial() plugin.Material
    ReplayWindowMaterial declares post-commit fact observation with gap
    recording on failure for the binding-window observer.

func SessionMaterialFromPayload(payload []byte) (state.SessionMaterial, error)
    SessionMaterialFromPayload builds session checkpoint material with required
    fact references from an encoded slice payload.

func SummarizeBand(
	ctx context.Context,
	addr event.Address,
	material string,
	resolveModel func(event.AgentID) (model.Model, bool),
) (string, error)
    SummarizeBand asks the addressed agent model resolved by resolveModel for
    one semantic summary of material.

func SummarizeProduct(
	ctx context.Context,
	addr event.Address,
	product replay.FoldProduct,
	gist func(context.Context, event.Address, string) (string, error),
	warnf func(string, ...any),
) replay.FoldProduct
    SummarizeProduct upgrades a history summary product with a semantic gist,
    falling back to mechanical text on degradation.

func UnmarshalSlice(payload []byte, unreadableErr error) (map[event.Address][]event.CompressRequest, error)
    UnmarshalSlice decodes and validates unanswered compression judgments keyed
    by full session address.

TYPES

type FoldWindow struct {
	// ContextWindow is the session context size the chain presents, in tokens.
	ContextWindow int
	// CompressThreshold is the share of that window the replayed projection may fill before the age fold runs.
	CompressThreshold float64
	// KeepRecentTasks is the number of recent task turns the age fold keeps whole.
	KeepRecentTasks int
}
    FoldWindow is the context window and fold policy one session chain
    registered under.

func (w FoldWindow) Normalized() FoldWindow
    Normalized fills unset or out-of-range fold shares and recent-turn counts
    from declaration defaults.

func (w FoldWindow) VolumeThresholdBytes() int
    VolumeThresholdBytes reports the rendered byte volume a projection of this
    window may carry before an age fold is due.
