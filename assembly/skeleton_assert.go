package assembly

import (
	"context"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/api/view"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/memory/query"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/tool/recall"
)

// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
//
// Compile-time assertions for the public face of the composition root: the sole
// assembly entry, the faces the host drives the assembled run through, and the
// exact shape of every declaration the root exports.
// The minimal public assembly entry keeps its declared shape: the contributed
// native pieces of one agent, one invocation's request, and the constructor and
// the two entries a caller drives the assembled run through.
var (
	_ = NativeAgent{}

	_ = InvokeRequest{}

	_ recall.Table = (*tierQuerySource)(nil)
	_ interface {
		GetParent(event.EventID) (event.EventID, error)
	} = (*tierQuerySource)(nil)

	_ func(context.Context, *config.Declaration, map[event.AgentID]NativeAgent, ...Option) (*Run, error) = Assemble

	// The recoverable state a caller contributes takes the seam a consumer mounts
	// through after boot, so the option and the registry entry keep one contract.
	_ func(state.Stateful) Option = WithStateSlice

	// The post-commit observation face is attached through its own option, so
	// the composed observer reads committed facts and observes nothing else.
	_ func(plugin.Observer) Option = WithTelemetry

	_ plugin.ObservationSink = plugin.Observer(nil)

	_ func(*Run, context.Context, InvokeRequest) (agent.Turn, error) = (*Run).Invoke

	_ func(*Run, context.Context, *config.Declaration, map[event.AgentID]NativeAgent) (state.PublishOutcome, error) = (*Run).Publish
)

// The event-driven model replacement wiring keeps its declared shapes: the
// lease attached per agent beside the rebuild a model configuration change
// runs, the capture the loop is driven through, and the diagnostic faces of the
// versions the leases installed and the changes that could not be filed.
var (
	_ func(event.AgentID, *rl.ModelLease, ...ModelLeaseOption) Option = WithModelLease

	_ func(func(string) (model.Model, error)) ModelLeaseOption = WithLeaseRebuild

	_ func(rl.Capture) Option = WithCapture

	_ func(*Run) []rl.ModelIdentity = (*Run).LeasePublications

	_ func(*Run) []error = (*Run).LeaseLosses

	_ = leaseState{lease: nil, rebuild: nil, publish: nil}
)

// The public SDK entries the host drives the assembled runtime through keep
// their declared shapes: the close face of the execution domain beside the
// bounded diagnostic reading of the query projection, and the thin command
// shell over both.
var (
	_ func(*Run, context.Context, agent.CloseRequest) (agent.DrainReport, error) = (*Run).Close

	_ func(*Run, context.Context, query.ListFilter) (query.Snapshot, error) = (*Run).Query

	// The After pass presentations settle on the diagnostic read face of the
	// assembled run, so the host reads the rendered views and the visible
	// observation gaps beside the committed facts.
	_ func(*Run) []view.Presentation = (*Run).Presentations

	// The safe request snapshots settle on the diagnostic read face of the
	// assembled run, so the host reads the fixed copy each model request was
	// made on beside the decision whose request it was fixed for.
	_ func(*Run) []RequestSnapshotRecord = (*Run).RequestSnapshots

	_ = RequestSnapshotRecord{Decision: "", Snapshot: rl.RequestSnapshot{}}
)

// The read port the assembled run answers the inventory through, the commit
// port its tasks are listed from and the task face its close settles through
// each satisfy the port the owner packages declare.
var (
	_ query.Reading         = runReading{}
	_ task.Commit           = (*runCommit)(nil)
	_ agent.DelegationTasks = closeFace{}
)

// The training record pipeline's adapter satisfies the loop's surviving evidence
// face across the package boundary: the composition root is where both sides
// meet, so the stitching of one admission onto one record pipeline is proven
// here and nowhere else.
var _ agent.Capture = rl.RecorderAdapter{}

// The session transcript face of the execution loop is satisfied by the run's
// own session history ledger across the package boundary: the composition root
// is where both sides meet, so the history source the loop reads one
// invocation's shared transcript from is proven here.
var _ agent.HistoryFace = (*Run)(nil)

// The age fold plugin of the request-context window is an instance of the
// material flow beside the reflection driver: it serves the same
// fact→observation port, observes every commit of the run, and reads the run's
// own live ledger and replay registrations through its session face. The read
// face of the projection the fold rewrites keeps its declared shape too.
var (
	_ plugin.Instance           = (*AgeFoldPlugin)(nil)
	_ plugin.PostCommitObserver = (*AgeFoldPlugin)(nil)

	_ func(SessionFolds) *AgeFoldPlugin = NewAgeFoldPlugin

	_ func(*AgeFoldPlugin) string      = (*AgeFoldPlugin).Name
	_ func(*AgeFoldPlugin) plugin.Port = (*AgeFoldPlugin).Port

	_ string = AgeFoldPluginName

	_                      = FoldWindow{ContextWindow: 0, CompressThreshold: 0, KeepRecentTasks: 0}
	_ func(FoldWindow) int = FoldWindow.VolumeThresholdBytes

	_ func(*Run, event.SessionID) ([]replay.ProjectionEntry, bool) = (*Run).ReplayEntries
)

// The compression consumer is the execution half of the same flow: an instance
// of the fact→observation port that reads the judgments a producer filed, the
// session face it reads them through, and the handoff a producer reaches it by.
var (
	_ plugin.Instance           = (*CompressionConsumer)(nil)
	_ plugin.PostCommitObserver = (*CompressionConsumer)(nil)
	_ compressExecutor          = (*CompressionConsumer)(nil)
	_ compressSessionSource     = ageFoldSessions{}
	_ compressProductStore      = ageFoldSessions{}

	_ func(compressSessionSource, compressProductStore) *CompressionConsumer = NewCompressionConsumer
	_ func(*AgeFoldPlugin, compressExecutor)                                 = (*AgeFoldPlugin).setExecutor

	_ func(*CompressionConsumer, context.Context, event.Address) error             = (*CompressionConsumer).Execute
	_ func(*CompressionConsumer, event.Address, event.CompressRequest, FoldWindow) = (*CompressionConsumer).Record
	_ func(*CompressionConsumer, event.CompressProduct)                            = (*CompressionConsumer).NoteProduct
	_ func(*CompressionConsumer) string                                            = (*CompressionConsumer).Name
	_ func(*CompressionConsumer) plugin.Port                                       = (*CompressionConsumer).Port

	_ string = CompressionConsumerName
)

// The producer of the closing round serves the same fact→observation port: it
// reads the segment a commit grew through the run's own chain face and files the
// judgment of a spent budget back on that chain.
var (
	_ plugin.Instance           = (*agent.FinalRoundPlanner)(nil)
	_ plugin.PostCommitObserver = (*agent.FinalRoundPlanner)(nil)
	_ agent.FinalRoundChain     = finalRoundChain{}

	_ func(agent.FinalRoundChain, func(event.AgentID) agent.FinalRoundPolicy) *agent.FinalRoundPlanner = agent.NewFinalRoundPlanner

	_ func(*agent.FinalRoundPlanner) string      = (*agent.FinalRoundPlanner).Name
	_ func(*agent.FinalRoundPlanner) plugin.Port = (*agent.FinalRoundPlanner).Port

	_ = agent.FinalRoundSegment{}

	_ string = agent.FinalRoundPlannerName
)
