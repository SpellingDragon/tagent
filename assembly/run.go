// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
package assembly

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	durableapi "github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/api/view"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/embedder"
	"github.com/SpellingDragon/tagent/memory/replay"
	"github.com/SpellingDragon/tagent/runtime/agent"
	pkgcheckpoint "github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/query"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
	"github.com/SpellingDragon/tagent/tool/subagent"

	trpclog "trpc.group/trpc-go/trpc-agent-go/log"
	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"

	"github.com/SpellingDragon/tagent/memory/ledger"
	tagentexec "github.com/SpellingDragon/tagent/tool/exec"
	mcpgw "github.com/SpellingDragon/tagent/tool/mcp"
)

// NativeAgent is what the embedding process contributes for one declared
// agent: the native model the agent runs against and the native tools visible
// to it. The assembly registers those tools through the task registration
// wrapper before the binding is published, so every call is admitted and
// settled through the task face.
//
// The redline list (4 rules):
// MUST register every declared tool through the task wrapper before the binding is published.
// MUST refuse the assembly by name when the declared model is nil.
// MUST NOT replace, cache or reorder the tools and plugin elements the host declares.
// MUST NOT let a native tool run beside the admission the task face keeps.
type NativeAgent struct {
	Model             model.Model
	Tools             []trpctool.CallableTool
	Plugins           []plugin.Instance
	reflectionSession event.SessionID
	reflectionOnly    []string
}

// InvokeRequest is one invocation admitted at the assembly entry: the
// responsibility range identity, the explicit agent session address it belongs
// to, the application's own episode boundary it belongs to and the native
// input messages ready for its first decision.
//
// The redline list (4 rules):
// MUST read the episode boundary from this input alone.
// MUST keep the input in the order the caller admits it.
// MUST NOT default the address to a most-recent session.
// MUST NOT derive an address or an episode from a session or a trace.
type InvokeRequest struct {
	InvocationID  event.InvocationID
	Address       event.Address
	Episode       event.EpisodeID
	TriggerSource string
	Input         []model.Message
	InputMeta     []map[string]string
}

type writerLedger interface {
	Begin(name string) func()
	Stopped() (bool, []string)
}

type continuationTable = interface {
	Served(taskID event.TaskID) bool
	Release(taskID event.TaskID)
	Reenter(ctx context.Context, taskID event.TaskID, input string) error
	Claim(taskID event.TaskID) error
	Abandon(taskID event.TaskID)
	Serve(ctx context.Context, taskID event.TaskID, input string, after func(error)) error
	Seed(taskID event.TaskID, declaration []byte, siteSession event.SessionID, builder subagent.Builder) error
}

type runMovement struct {
	registry *task.MemoryRegistry
	store    *state.MemoryStore
}

// Advance records one write of the session chain this run keeps: the fact chain is an input round a consumer may still owe, so a committed fact moves the task account's sequence at the write point.
func (m runMovement) Advance() {
	if m.registry != nil {
		m.registry.Add(1)
	}
}

// Read reports the accounts of this run at the instant a rest judgment stands: the task chain's sequence beside the mailbox's, each read from the account that advances it.
func (m runMovement) Read() uint64 {
	var seq uint64
	if m.registry != nil {
		seq += m.registry.Load()
	}
	if m.store != nil {
		seq += m.store.Load()
	}
	return seq
}

type rlSamplingHost interface {
	OpenSampling() (*rl.CaptureAdapter, *rl.RecorderAdapter, rl.Capture, error)
	SamplingState() (bool, rl.CaptureScope, []rl.DecisionSnapshot)
	CaptureScope() rl.CaptureScope
}

type rlLeaseHost interface {
	BindLease(agentID event.AgentID, lease *rl.ModelLease, rebuild func(string) (model.Model, error), publish func(rl.ModelIdentity, model.Model) error, observer *rl.LeaseObserver, onlyIfAbsent bool)
	LeaseEntry(agentID event.AgentID) (*rl.ModelLease, func(string) (model.Model, error), func(rl.ModelIdentity, model.Model) error, bool)
	LeaseAgentIDs() []event.AgentID
}

type rlObserverHost interface {
	SetObserver(agentID event.AgentID, observer *rl.LeaseObserver)
	ObserverOf(agentID event.AgentID) *rl.LeaseObserver
}

type rlAccountHost interface {
	RecordPublication(identity rl.ModelIdentity)
	RecordLoss(err error)
	LeaseRecords() ([]rl.ModelIdentity, []error)
}

type runLifecycleState struct {
	current            state.StatePlan
	natives            map[event.AgentID]NativeAgent
	recovery           task.RestoreReport
	restoreStage       stageSpan
	observationEnabled bool
	occupancy          *state.Occupancy
	authority          *state.Authority
	inspector          state.Subject
	admission          *task.MemoryAdmission
	writers            writerLedger
	progress           chan struct{}
	continuations      continuationTable
}

type runFactState struct {
	watermark      meditation.WatermarkGate
	projection     *query.Projection
	retrieval      *retrievalSupply
	embedder       memory.Embedder
	factOrder      []event.EventID
	controlFacts   int
	controlScanned int
	plugins        []plugin.Instance
	factSeq        uint64
	holds          []*task.HoldBook
}

type runCheckpointState struct {
	landing          sync.Mutex
	flight           commitFence
	checkpointSlices map[string]bool
	landedSeq        map[int]int64
	records          publicationRecords
}

type runHostSeams struct {
	approver    task.Approver
	policy      plugin.Governor
	enforcement governance.Enforcement
	execManager *tagentexec.Manager
	genFaces    GenerationFaces
	mcpServers  *mcpgw.ServerRegistry
	mcpGateways *mcpgw.Gateways
	mcpBinder   *mcpgw.Binder
	observer    telemetryObserver
	presented   []view.Presentation
	fixers      map[event.AgentID]*fileFixer
	ageFold     *AgeFoldPlugin
	finalRound  *agent.FinalRoundPlanner
	rlSampling  rlSamplingHost
	rlBinder    rlLeaseHost
	rlWatchers  rlObserverHost
	rlAccount   rlAccountHost
}

// Run is the assembled runtime of the minimal entry: the shared faces, the
// sole publication entry, the execution loop over them, the fact ledger the
// tool results are recorded in, and the close and read faces the public SDK
// drives the runtime through. Every face it reads is read from the owner that
// already holds that fact, so the run keeps no second copy of the live scene;
// the one part of the scene it holds in its own right is the session transcript,
// which is the execution scene's read-out face rather than a copy of what an
// owner holds. The serializable scene is its facts beside its configuration,
// never a snapshot of the conversation body: the durable fact chain carries what
// survives a restart, and the body a later process reads back is recovered by
// replaying that chain instead of restoring a body snapshot kept beside the
// facts.
//
// The redline list (4 rules):
// MUST borrow through the sole publication entry and carry that generation's retirement drain.
// MUST read every face from the owner that already holds the fact.
// MUST NOT keep a second live copy of the scene inside the run.
// MUST NOT admit new input past the gate the close already closed.
type Run struct {
	mu               sync.Mutex
	instance         event.InstanceID
	bindings         *state.Bindings
	publisher        *state.Publisher
	store            *state.MemoryStore
	commit           *runCommit
	registry         *task.MemoryRegistry
	manager          *task.MemoryManager
	delegations      *agent.Delegator
	tier             *ledger.Tier
	loop             *agent.Loop
	sites            map[event.Address]bool
	facts            map[event.EventID]event.Event
	sessionFactCount map[event.SessionID]int
	movement         runMovement
	states           *state.StateRegistry
	sessionCuts      map[anchorSlot]event.CheckpointOffset
	genRegistry      *state.GenRegistry
	replays          map[event.Address]replayEntry
	compress         *CompressionConsumer
	closing          bool
	closeDrained     bool
	closeReturned    bool

	runLifecycleState
	runFactState
	runCheckpointState
	runHostSeams
}

// Assemble builds the minimal public assembly of the runtime and publishes the
// first binding generation of the declaration before it returns: the shared
// faces are established in order, the tools of every agent are registered
// through the task wrapper, and the candidate passes the sole publication
// entry under the governance the assembly is configured with. A formal
// assembly carries no stand-in governance and is refused by name beside none.
// With a storage tier configured, the task facts persist through that tier and
// the chains it already holds are folded back into the registry before the
// assembly returns. A construction or publication failure frees only what that
// candidate acquired and returns the failure as the cause.
//
// The loop borrows through the sole publication entry, so every borrow carries
// the retirement drain of the generation it took.
// The redline list (4 rules):
// MUST establish the shared faces in order and publish the first binding generation before it returns.
// MUST free only what the failed candidate acquired.
// MUST NOT carry a stand-in governance in a formal assembly.
// MUST NOT return a half-assembled run beside a publication failure.
//
// - The producer of the closing round reads the budget its own agent declares over the same declaration the loop's table was set from, so the judgment the chain carries names the policy the drive runs under.
// - The consumer of compression judgments is an instance of the material flow like the fold that judges them, so every agent's After pass executes the judgments already filed instead of waiting for a producer to hand them over.
// - The producer of the closing round is an instance of the same flow: every agent's After pass judges the budget of the segment its commit grew, so the closing round of a spent budget stands on the chain as the fact it is.
// - The loop builds the writer ledger for itself and the run reads it through the loop, so the close judges the very registrations the productions made.
// - The run-level plugin factories run in the order their options were applied and each exactly once, and a factory that fails stops the sequence with its position named and mounts nothing any factory answered.
// - The recoverable state a caller contributes mounts on the run's state seam ahead of the boot restore, so the cut restores into the holder the caller declared instead of waiting for a mount that comes after it.
func Assemble(ctx context.Context, decl *config.Declaration, agents map[event.AgentID]NativeAgent, opts ...Option) (*Run, error) {
	return assemble(ctx, decl, agents, true, opts...)
}

func assemble(ctx context.Context, decl *config.Declaration, agents map[event.AgentID]NativeAgent, trimAfterSeed bool, opts ...Option) (*Run, error) {
	if decl == nil {
		return nil, errors.New("tagent: the assembly carries no declaration")
	}
	var cfg assemblyConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.governance == nil {
		return nil, ErrGovernanceMissing
	}
	if err := cfg.resolveMemory(); err != nil {
		return nil, err
	}
	for id, held := range cfg.leases {
		if held.lease == nil {
			return nil, fmt.Errorf("%w: agent %q", ErrModelLeaseMissing, id)
		}
		if !declaresAgent(decl, id) {
			return nil, fmt.Errorf("%w: agent %q", ErrModelLeaseUndeclared, id)
		}
	}
	rlRuntime := rl.NewLeaseRuntime(cfg.recorder, cfg.capture)
	r := &Run{
		instance:         newInstanceID(),
		bindings:         state.NewBindings(),
		sites:            map[event.Address]bool{},
		facts:            map[event.EventID]event.Event{},
		sessionFactCount: map[event.SessionID]int{},
		replays:          map[event.Address]replayEntry{},
		sessionCuts:      map[anchorSlot]event.CheckpointOffset{},
		states:           state.NewStateRegistry(),
		genRegistry:      state.NewGenRegistry(),
		runLifecycleState: runLifecycleState{
			occupancy: state.NewOccupancy(),
			inspector: inspectorSubject,
			admission: task.NewMemoryAdmission(),
			progress:  make(chan struct{}, 1),
		},
		runCheckpointState: runCheckpointState{
			landedSeq: map[int]int64{},
		},
		runHostSeams: runHostSeams{
			approver:    cfg.approver,
			enforcement: cfg.enforcement,
			observer:    cfg.observer,
			execManager: cfg.execManager,
			genFaces:    cfg.genFaces,
			fixers:      map[event.AgentID]*fileFixer{},
			rlSampling:  rlRuntime,
			rlBinder:    rlRuntime,
			rlWatchers:  rlRuntime,
			rlAccount:   rlRuntime,
		},
	}
	if cfg.observer != nil {
		r.enableGenerationObservation()
	}
	for _, slice := range []state.Stateful{projectionStateSlice{run: r}, inputsStateSlice{run: r}, compressStateSlice{run: r}} {
		if _, err := r.states.Register(slice); err != nil {
			return nil, err
		}
	}
	for position, holder := range cfg.stateSlices {
		if reserved := holder.StateName(); pkgcheckpoint.IsFallbackSlice(reserved) {
			return nil, fmt.Errorf("tagent: the contributed state slice %q is named like the framework's own slice; the name is reserved for the framework holder its fallback states", reserved)
		}
		if _, err := r.states.Register(holder); err != nil {
			return nil, fmt.Errorf("tagent: mount the state slice %d of %d the caller contributed: %w", position+1, len(cfg.stateSlices), err)
		}
	}
	for id, held := range cfg.leases {
		r.rlBinder.BindLease(id, held.lease, held.rebuild, held.publish, nil, false)
	}
	for _, reg := range cfg.genRegistrations {
		if err := r.genRegistry.Register(reg); err != nil {
			return nil, err
		}
	}
	for _, port := range cfg.genPorts {
		port.bind(r)
	}
	traceStart := time.Now()
	booTTrace := func(name string) {
		if os.Getenv("TAGENT_BOOT_TRACE") == "1" {
			assemblyInfo("tagent: boot trace phase=%s elapsed=%s", name, time.Since(traceStart).Round(time.Microsecond))
		}
	}
	booTTrace("built")
	if cfg.reflectionAnchors != "" {
		anchors, err := meditation.NewAnchorStore(cfg.reflectionAnchors)
		if err != nil {
			return nil, err
		}
		r.watermark = anchors
	}
	if len(cfg.pluginBuilders) > 0 {
		var contributed []plugin.Instance
		for position, build := range cfg.pluginBuilders {
			instances, err := build(r)
			if err != nil {
				return nil, fmt.Errorf("tagent: build the run-level plugins of factory %d of %d: %w", position+1, len(cfg.pluginBuilders), err)
			}
			contributed = append(contributed, instances...)
		}
		r.plugins = contributed
	}
	if err := r.mountBuiltinPlugins(); err != nil {
		return nil, err
	}
	r.authority = state.NewAuthority()
	var durable *state.DurableCommit
	var tier *ledger.Tier
	assembled := false
	defer func() {
		if !assembled && tier != nil {
			_ = tier.Close()
		}
	}()
	if cfg.storage != nil {
		storage := *cfg.storage
		storage.WriteRights = true
		opened, err := ledger.OpenTier(ctx, storage)
		if err != nil {
			return nil, err
		}
		tier = opened
		assemblyInfo("tagent: storage tier opened tier=%s durable=%t root=%s",
			tier.Capabilities.Tier, tier.Capabilities.Durable, cfg.storage.Root)
		if !tier.Capabilities.Durable {
			assemblyWarn("tagent: storage tier keeps no record across process exit tier=%s restored=none",
				tier.Capabilities.Tier)
		}
		durable = state.NewEmptyDurableCommit(ledger.TierFactLog(tier), nil)
		r.commit = &runCommit{inner: durable, held: map[event.TaskID]bool{}}
		booTTrace("storage")
	}
	r.records.attach(tier)
	if durable == nil {
		r.commit = &runCommit{inner: task.NewMemoryCommit(nil), held: map[event.TaskID]bool{}}
	}
	if durable != nil {
		r.store = state.NewMemoryStore(r.authority, durable)
	} else {
		r.store = state.NewMemoryStore(r.authority)
	}
	r.registry = task.NewMemoryRegistry(r.commit, r.admission, task.WithActivity(r.noteProgress), task.WithTerminalTTL(cfg.terminalTTL()))
	if _, err := r.states.Register(state.NewMailboxState(r.store)); err != nil {
		return nil, err
	}
	tasks := tasksStateSlice{run: r, registry: r.registry, receipts: durableReceipts(durable), account: durable, tier: tier}
	if _, err := r.states.Register(tasks); err != nil {
		return nil, err
	}
	if durable != nil {
		r.flight.fence().RegisterRestoreSeat(tasks)
	}
	r.movement = runMovement{registry: r.registry, store: r.store}
	r.manager = task.NewMemoryManager(r.registry, nil, task.WithEnvelopeDeliverer(r.deliver))
	r.delegations = agent.NewDelegator(closeGate{run: r, face: closeFace{manager: r.manager, registry: r.registry}}, r.bindings, r.instance)
	r.publisher = state.NewPublisher(r.bindings, publishContract, cfg.governance, &r.records)
	r.publisher.ObserveRetirements(r.recordGenerationRetirement)
	r.loop = agent.NewLoop(r.publisher, r.occupancy, r.instance, r.resolveFact)
	r.writers = r.loop
	r.delegations.SetResident(r.loop)
	r.loop.SetHistory(r)
	r.loop.SetPresentations(r.takePresentation)
	r.loop.SetFactCommit(func(evt event.Event) (event.EventID, error) {
		if evt.Type == event.TypeExternalInput && evt.Meta[event.MetaKeyTriggerSource] == event.LineageDelegation && evt.Owner.IsComplete() {
			r.mu.Lock()
			established := r.sites[evt.Owner]
			r.mu.Unlock()
			if !established {
				if err := r.establish(context.Background(), evt.Owner); err != nil {
					return "", err
				}
			}
		}
		return r.commitFactChecked(context.Background(), evt)
	})
	r.loop.SetFactCommitScoped(func(evt event.Event, scope durableapi.Scope) (event.EventID, error) {
		return r.commitFactCheckedScoped(context.Background(), evt, scope)
	})
	r.loop.SetFactPipelines(r.factPipeline)
	r.loop.SetRequestFace(r.requestBoundary)
	inventory := query.NewInventory(hostReading{runReading: runReading{run: r}, approvals: cfg.approvals})
	r.projection = query.NewProjection(inventory, projectionWindow)
	r.mcpServers = mcpgw.NewServerRegistry()
	r.mcpGateways = mcpgw.NewGateways(r.mcpServers, mcpgw.NewRegistryDiscovery())
	r.mcpBinder = mcpgw.NewBinder(r.mcpServers)
	if err := r.mountLeaseObservers(); err != nil {
		return nil, err
	}
	if err := r.mountCapture(); err != nil {
		return nil, err
	}
	if cfg.bootReconcile != nil {
		if err := cfg.bootReconcile(ctx, r, decl, agents); err != nil {
			return nil, err
		}
	} else if adopted, err := r.adoptRecordedPublication(ctx, decl, agents); err != nil {
		return nil, err
	} else if !adopted {
		if _, err := r.Publish(ctx, decl, agents); err != nil {
			return nil, err
		}
	}
	if durable != nil {
		if err := r.restoreCheckpointState(ctx, tier); err != nil {
			return nil, err
		}
		r.judgeContributedSliceCoverage()
		for _, s := range durable.LoadStats().Scans {
			assemblyInfo("tagent: durable load scan prefix=%s keys=%d bytes=%d elapsed=%s",
				s.Prefix, s.Keys, s.Bytes, s.Elapsed.Round(time.Microsecond))
		}
		if err := r.restoreInMemoryState(ctx, durable); err != nil {
			return nil, err
		}
		booTTrace("restoreChains")
	}
	if tier != nil {
		supply, err := supplyRetrieval(ctx, tier, cfg.embedder)
		if err != nil {
			return nil, err
		}
		booTTrace("supplyRetrieval")
		landed, err := r.seedReplay(ctx, tier)
		if err != nil {
			return nil, err
		}
		booTTrace("seedReplay")
		r.mu.Lock()
		r.retrieval = supply
		r.tier = tier
		r.mu.Unlock()
		r.landing.Lock()
		r.landedSeq = landed
		r.landing.Unlock()
		if trimAfterSeed {
			r.trimSeededFacts()
		}
	}
	r.mu.Lock()
	r.embedder = cfg.embedder
	r.mu.Unlock()
	if err := r.convergeGenerationRetirements(ctx); err != nil {
		return nil, err
	}
	booTTrace("converge")
	r.startCheckpointFiler(ctx)
	assembled = true
	return r, nil
}

// Publish runs one declaration's candidate binding through the sole publication entry and reports how the attempt took effect.
func (r *Run) Publish(ctx context.Context, decl *config.Declaration, agents map[event.AgentID]NativeAgent) (state.PublishOutcome, error) {
	return r.publishDeclared(ctx, decl, agents, publicationWindow{})
}

const generationLeaseKind = "gen"

func (r *Run) publishDeclared(ctx context.Context, decl *config.Declaration, agents map[event.AgentID]NativeAgent, window publicationWindow) (state.PublishOutcome, error) {
	if decl == nil {
		return state.PublishOutcome{}, errors.New("tagent: the candidate carries no declaration")
	}
	r.genRegistry.LockPublish()
	defer r.genRegistry.UnlockPublish()
	fingerprint, err := config.Fingerprint(*decl)
	if err != nil {
		return state.PublishOutcome{}, err
	}
	fingerprint = publicationFingerprint(fingerprint, window.dialectKey)
	servers := declaredServersOf(decl)
	if err := mcpgw.ValidateDeclared(servers); err != nil {
		return state.PublishOutcome{}, err
	}
	plan := state.OrgPlan{
		Declaration: decl,
		Baseline:    r.publisher.Baseline(),
		Fingerprint: fingerprint,
	}
	gen := state.Generation(r.publisher.Current().Generation + 1)
	built, err := r.genRegistry.Build(ctx, decl, gen)
	if err != nil {
		return state.PublishOutcome{}, err
	}
	if r.genFaces != nil {
		faces, ok := r.genFaces.Face(gen)
		if !ok {
			built.Restore()
			return state.PublishOutcome{}, errors.Join(
				fmt.Errorf("tagent: the consumer side built no native face for generation %d", gen),
				built.Release(ctx),
			)
		}
		agents = faces
	}
	cand, err := prepare(ctx, plan, r.suppliers(decl, agents))
	if err != nil {
		built.Restore()
		return state.PublishOutcome{}, errors.Join(err, built.Release(ctx))
	}
	for _, consumer := range built {
		if consumer.Resources.Resources == nil {
			continue
		}
		ref := cand.Resources.Register(generationLeaseKind, state.GenLeaseKey(gen, consumer.Name), consumer.Resources.Resources.ReleaseAll)
		cand.Plan.Leases = append(cand.Plan.Leases, ref)
	}
	cand = cand.WithWindow(window.previous, window.previousFingerprint, window.models, window.dimensions, window.at)
	outcome, err := r.publisher.Publish(ctx, cand)
	if outcome.Result != state.PublishApplied {
		built.Restore()
	}
	if err == nil {
		r.loop.SetFinalRound(finalRoundPolicy(decl))
		r.loop.SetAgentFinalRounds(agentFinalRoundPolicies(decl))
		r.mu.Lock()
		r.current = cand.Plan
		r.natives = agents
		r.mu.Unlock()
		if err := r.bindMCPServers(ctx, servers); err != nil {
			return outcome, err
		}
	}
	return outcome, err
}

func publicationFingerprint(fingerprint, dialectKey string) string {
	if dialectKey == "" {
		return fingerprint
	}
	return fingerprint + "|host:" + dialectKey
}

func declaredServersOf(decl *config.Declaration) []mcpgw.DeclaredServer {
	names := make([]string, 0, len(decl.Servers))
	for name := range decl.Servers {
		names = append(names, name)
	}
	sort.Strings(names)
	servers := make([]mcpgw.DeclaredServer, 0, len(names))
	for _, name := range names {
		spec := decl.Servers[name]
		servers = append(servers, mcpgw.DeclaredServer{
			Name:      name,
			Transport: spec.Transport,
			URL:       spec.URL,
			APIKeyEnv: spec.APIKeyEnv,
		})
	}
	return servers
}

func (r *Run) bindMCPServers(ctx context.Context, servers []mcpgw.DeclaredServer) error {
	if r.mcpBinder == nil {
		return mcpgw.ErrRegistryMissing
	}
	if err := r.mcpBinder.Bind(ctx, servers); err != nil {
		return fmt.Errorf("tagent: bind the declared MCP servers: %w", err)
	}
	return nil
}

// NarrowFace narrows the face one agent may see from the next request boundary on, or opens it again when the selection carries no list: the binding is not republished, so the change reaches the very next request.
func (r *Run) NarrowFace(ctx context.Context, agent event.AgentID, selection state.VisibleSelection) error {
	handle, err := r.bindings.Borrow(ctx, agent)
	if err != nil {
		return err
	}
	defer func() { _ = handle.Release(ctx) }()
	resources, ok := handle.Binding.Set.(*state.ToolResources)
	if !ok {
		return fmt.Errorf("tagent: agent %q carries no tool resources to narrow", agent)
	}
	resources.SetVisible(selection)
	return nil
}

// SessionToolNames reports the tool names one session's request face exposes, in the order the request emits them.
func (r *Run) SessionToolNames(agent event.AgentID, session event.SessionID) ([]string, error) {
	ctx := context.Background()
	handle, err := r.bindings.Borrow(ctx, agent)
	if err != nil {
		return nil, err
	}
	defer func() { _ = handle.Release(ctx) }()
	_, order := state.ToolFace(handle.Binding, session)
	return append([]string(nil), order...), nil
}

// CloseMCPServers releases every MCP server the live registry holds: the close closes each server's connection exactly once, waits for the calls still in flight and answers the release errors it accumulated.
func (r *Run) CloseMCPServers() error {
	if r.mcpServers == nil {
		return nil
	}
	return r.mcpServers.Close()
}

func (r *Run) closeStorage() error {
	return r.tier.Close()
}

func finalRoundPolicy(decl *config.Declaration) agent.FinalRoundPolicy {
	return finalRoundPolicyOf(finalRoundSpecOf(decl))
}

func agentFinalRoundPolicies(decl *config.Declaration) map[event.AgentID]agent.FinalRoundPolicy {
	policies := make(map[event.AgentID]agent.FinalRoundPolicy, len(decl.Agents))
	for _, spec := range decl.Agents {
		if spec.FinalRound == (config.FinalRoundSpec{}) {
			continue
		}
		policies[event.AgentID(spec.ID)] = finalRoundPolicyOf(spec.FinalRound)
	}
	return policies
}

func finalRoundPolicyOf(spec config.FinalRoundSpec) agent.FinalRoundPolicy {
	return agent.FinalRoundPolicy{
		MaxRounds: spec.MaxRounds,
		Budget:    time.Duration(spec.BudgetSeconds * float64(time.Second)),
		Timeout:   time.Duration(spec.TimeoutSeconds * float64(time.Second)),
		Prompt:    spec.Prompt,
	}
}

func specOfLocked(decl *config.Declaration, id event.AgentID) config.AgentSpec {
	if decl == nil {
		return config.AgentSpec{}
	}
	for _, spec := range decl.Agents {
		if event.AgentID(spec.ID) == id {
			return spec
		}
	}
	return config.AgentSpec{}
}

func (r *Run) agentSpecOf(id event.AgentID) config.AgentSpec {
	r.mu.Lock()
	defer r.mu.Unlock()
	return specOfLocked(r.current.Plan.Declaration, id)
}

func (r *Run) publishedEntry() event.AgentID {
	r.mu.Lock()
	defer r.mu.Unlock()
	return entryOfDeclaration(r.current.Plan.Declaration)
}

func (r *Run) publishedOrganization(agentID event.AgentID) (event.AgentID, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	decl := r.current.Plan.Declaration
	return entryOfDeclaration(decl), decl == nil || declaresAgent(decl, agentID)
}

func entryOfDeclaration(decl *config.Declaration) event.AgentID {
	if decl == nil {
		return ""
	}
	return event.AgentID(strings.TrimSpace(decl.Entry))
}

func finalRoundSpecOf(decl *config.Declaration) config.FinalRoundSpec {
	for _, spec := range decl.Agents {
		if spec.ID == decl.Entry {
			return spec.FinalRound
		}
	}
	return config.FinalRoundSpec{}
}

func durableReceipts(durable *state.DurableCommit) task.SettleAccount {
	if durable == nil {
		return nil
	}
	return durable
}

func (r *Run) restoreInMemoryState(ctx context.Context, durable *state.DurableCommit) error {
	report, err := r.restoreChains(ctx, durable)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.recovery = report
	r.mu.Unlock()
	return nil
}

func (r *Run) restoreCheckpointState(ctx context.Context, tier *ledger.Tier) error {
	if tier == nil {
		return nil
	}
	chains, framework, stated, err := r.discoverBootCuts(ctx, tier)
	if err != nil {
		return err
	}
	seatFromCut := len(chains) == 0
	restored := false
	if _, held, err := r.restoreNewestCheckpoint(ctx, tier, framework, stated, seatFromCut); err != nil {
		return err
	} else {
		restored = held
	}
	if !restored {
		if err := r.seatRestoreState(ctx, nil); err != nil {
			return err
		}
		if err := r.states.RestoreEmptyState(ctx); err != nil {
			return err
		}
	}
	if err := r.restoreSessionCheckpoints(ctx, tier, chains); err != nil {
		return err
	}
	if !restored {
		return nil
	}
	return r.restoreCoverageState(ctx, tier)
}

func (r *Run) restoreChains(ctx context.Context, durable *state.DurableCommit) (task.RestoreReport, error) {
	started := time.Now()
	owners := runOwners{bindings: r.bindings}
	merged := task.RestoreReport{}
	coverage := r.registry.CheckpointCoverage()
	chains := durable.TaskIDs()
	folded := task.RestoreReport{}
	var covered []event.TaskID
	links := 0
	for _, taskID := range chains {
		revision, stated := coverage[taskID]
		if stated && durable.Revision(taskID) <= revision {
			covered = append(covered, taskID)
			continue
		}
		chain, err := durable.Records(ctx, taskID)
		if err != nil {
			assemblyError("tagent: restore stopped task=%s err=%v", taskID, err)
			return merged, err
		}
		if stated {
			chain = chainPast(chain, revision)
		}
		links += len(chain)
		report, err := r.registry.Restore(ctx, chain, owners)
		if err != nil {
			assemblyError("tagent: restore stopped task=%s err=%v", taskID, err)
			return merged, err
		}
		if stated {
			for i := range report.Tasks {
				report.Tasks[i].Recovered = true
			}
		}
		folded.Tasks = append(folded.Tasks, report.Tasks...)
		for _, outcome := range report.Tasks {
			if outcome.Recovered {
				r.commit.remember(outcome.TaskID)
			}
		}
	}
	restored, err := r.registry.CheckpointRestored(ctx, covered, owners)
	if err != nil {
		assemblyError("tagent: restore stopped at the tasks the checkpoint states err=%v", err)
		return merged, err
	}
	byTask := make(map[event.TaskID]task.RestoreReport, len(chains))
	for _, outcome := range folded.Tasks {
		held := byTask[outcome.TaskID]
		held.Tasks = append(held.Tasks, outcome)
		byTask[outcome.TaskID] = held
	}
	for _, outcome := range restored.Tasks {
		held := byTask[outcome.TaskID]
		held.Tasks = append(held.Tasks, outcome)
		byTask[outcome.TaskID] = held
		r.commit.remember(outcome.TaskID)
	}
	merged.Tasks = make([]task.RestoreOutcome, 0, len(chains))
	for _, taskID := range chains {
		merged.Tasks = append(merged.Tasks, byTask[taskID].Tasks...)
	}
	recovered, dropped := restoredCounts(folded)
	closed := time.Now()
	r.restoreStage = stageSpan{begin: started, end: closed}
	assemblyInfo("tagent: restore folded chains=%d links=%d covered=%d recovered=%d dropped=%d elapsed=%s",
		len(chains)-len(covered), links, len(covered), recovered, dropped, closed.Sub(started).Round(time.Microsecond))
	return merged, nil
}

type stageSpan struct {
	begin time.Time
	end   time.Time
}

func (r *Run) restoreStageSpan() stageSpan {
	return r.restoreStage
}

func chainPast(chain []task.TaskRecord, revision int64) []task.TaskRecord {
	past := make([]task.TaskRecord, 0, len(chain))
	for _, link := range chain {
		if link.Fact.ExpectedRevision < revision {
			continue
		}
		past = append(past, link)
	}
	return past
}

func restoredCounts(report task.RestoreReport) (recovered, dropped int) {
	for _, outcome := range report.Tasks {
		if outcome.Recovered {
			recovered++
			continue
		}
		dropped++
	}
	return recovered, dropped
}

// Recovery reports how the assembly folded the durable chains its storage already held at startup: one outcome per task the fold covered, which is the open work of the cut beside the chains the storage committed past it.
func (r *Run) Recovery() task.RestoreReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	return task.RestoreReport{Tasks: append([]task.RestoreOutcome(nil), r.recovery.Tasks...)}
}

func newInstanceID() event.InstanceID {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic("tagent: mint the runtime instance identity: " + err.Error())
	}
	return event.InstanceID(hex.EncodeToString(buf[:]))
}

func assemblyDebug(format string, args ...any) {
	if trpclog.Default == nil {
		return
	}
	defer func() { _ = recover() }()
	trpclog.Default.Debugf(format, args...)
}

// assemblyInfo renders one line of the assembly face at INFO: the storage tier
// the assembly opened, the per-prefix read cost of the durable load (five scan
// lines beside a durable tier) and what the fold of the durable chains
// recovered from it. One assembly writes a bounded line set, so the INFO stream
// stays proportional to the assemblies a process builds.
//
// The redline list (3 rules):
// MUST stay a bypass: a failing logger is a missing line, never a failed assembly.
// MUST write one line per opened tier, five scan lines per durable load, and one per completed fold.
// MUST NOT render the stored records, the prompts or the model output.
func assemblyInfo(format string, args ...any) {
	if trpclog.Default == nil {
		return
	}
	defer func() { _ = recover() }()
	trpclog.Default.Infof(format, args...)
}

// assemblyWarn renders one line of the assembly face at WARN: the tier the
// assembly opened holds nothing across process exit, so the run starts beside no
// chain and restores nothing. The claim a durable tier would let the process
// make is weaker, and a quieter level would leave that change unsaid.
//
// The redline list (3 rules):
// MUST stay a bypass: a failing logger is a missing line, never a failed assembly.
// MUST write one line per tier that guarantees no durability.
// MUST NOT render the stored records, the prompts or the model output.
func assemblyWarn(format string, args ...any) {
	if trpclog.Default == nil {
		return
	}
	defer func() { _ = recover() }()
	trpclog.Default.Warnf(format, args...)
}

// assemblyError renders one line of the assembly face at ERROR: a fold of the
// durable chains that stopped before it covered every chain. The assembly is
// refused beside it, so nothing runs on a partially folded scene.
//
// The redline list (3 rules):
// MUST stay a bypass: a failing logger is a missing line, never a changed refusal.
// MUST write one line per fold that stopped.
// MUST NOT render the stored records, the prompts or the model output.
func assemblyError(format string, args ...any) {
	if trpclog.Default == nil {
		return
	}
	defer func() { _ = recover() }()
	trpclog.Default.Errorf(format, args...)
}

var publishContract = state.PublishContract{Required: []state.CheckName{"eval", "benchmark", "apply-gate"}}

// ErrGovernanceMissing reports a formal assembly that carries no governance: the sole publication entry is driven under a real governance and never under a stand-in that passes every required check by construction.
var ErrGovernanceMissing = errors.New("tagent: the formal assembly carries no governance")

// ErrRetrievalUnwired reports a recall against a run assembled beside no storage tier: the retrieval face reads the durable chain on demand, and a run whose facts live only in memory carries no such store, so the recall is refused by name instead of answered as an empty reference set that would read as "nothing was found".
var ErrRetrievalUnwired = errors.New("tagent: the run carries no retrieval face (assembled beside no storage)")

type telemetryObserver interface {
	Observe(ctx context.Context, evt event.Event) error
}

type assemblyConfig struct {
	hostSender        MessageSender
	governance        state.Governance
	approver          task.Approver
	approvals         *approval.ApprovalManager
	enforcement       governance.Enforcement
	storage           *ledger.StorageConfig
	embedder          memory.Embedder
	recorder          rl.Recorder
	observer          telemetryObserver
	execManager       *tagentexec.Manager
	genRegistrations  []state.GenRegistration
	genFaces          GenerationFaces
	genPorts          []hostGenerationPort
	reflectionAnchors string
	pluginBuilders    []func(*Run) ([]plugin.Instance, error)
	stateSlices       []state.Stateful
	memory            *MemoryPlan
	leases            map[event.AgentID]leaseState
	capture           rl.Capture
	taskTerminalTTL   time.Duration
	bootReconcile     func(context.Context, *Run, *config.Declaration, map[event.AgentID]NativeAgent) error
}

func withBootConfigReconcile(reconcile func(context.Context, *Run, *config.Declaration, map[event.AgentID]NativeAgent) error) Option {
	return func(c *assemblyConfig) { c.bootReconcile = reconcile }
}

// Option configures the formal assembly at construction.
type Option = HostOption

func withTaskTerminalTTL(ttl time.Duration) Option {
	return func(c *assemblyConfig) { c.taskTerminalTTL = ttl }
}

func (c *assemblyConfig) terminalTTL() time.Duration {
	switch {
	case c == nil:
		return task.DefaultTerminalTTL
	case c.taskTerminalTTL < 0:
		return 0
	case c.taskTerminalTTL == 0:
		return task.DefaultTerminalTTL
	}
	return c.taskTerminalTTL
}

// WithGovernance attaches the governance every publication of this assembly is decided under.
func WithGovernance(governance state.Governance) Option {
	return func(c *assemblyConfig) { c.governance = governance }
}

// WithApprover attaches the approval ruling every call admitted through the registration wrapper of this assembly is decided under.
func WithApprover(approve task.Approver) Option {
	return func(c *assemblyConfig) { c.approver = approve }
}

// WithApprovals attaches the approval book a host document's risk table grades through: a document that declares risk_rules is opened as a policy over this book, so a call at the critical grade registers one approval request and parks in the approval wait, and the book stays the one external approvers rule through.
func WithApprovals(approvals *approval.ApprovalManager) Option {
	return func(c *assemblyConfig) { c.approvals = approvals }
}

// WithEnforcement names the enforcement grade this assembly admits calls under.
func WithEnforcement(grade governance.Enforcement) Option {
	return func(c *assemblyConfig) { c.enforcement = grade }
}

// WithStorage opens the named storage tier for this assembly and stores the task facts through it: every fact the run commits lands on the tier's own fact log, and the chains that log already holds are folded back at assembly.
func WithStorage(cfg ledger.StorageConfig) Option {
	return func(c *assemblyConfig) { c.storage = &cfg }
}

// WithEmbedder attaches the binding the retrieval face calls only while a query scores its candidates.
func WithEmbedder(embedder memory.Embedder) Option {
	return func(c *assemblyConfig) { c.embedder = embedder }
}

// WithRecorder attaches the training record pipeline this assembly derives its attempt records through: the run admits a decision's request view and an attempt's reduced outcome once, and the pipeline writes one attempt record per admission exactly as the attempt observed it, so a recorded outcome is never re-derived beside the model's own.
func WithRecorder(recorder rl.Recorder) Option {
	return func(c *assemblyConfig) { c.recorder = recorder }
}

// WithTelemetry attaches the post-commit observation face this assembly observes every committed fact through: the fact is read back from the committed ledger unchanged and handed to the observer, so the observation is a read-only attachment to facts that already committed and never a second source of truth beside that ledger.
func WithTelemetry(observer telemetryObserver) Option {
	return func(c *assemblyConfig) { c.observer = observer }
}

// WithMemoryPlan opens the merged memory declaration of one organization: the storage tier every declaring agent shares, the embedding binding its recall vocabulary generates its vectors under and the retrieval tuning its engine names.
func WithMemoryPlan(plan *MemoryPlan) Option {
	return func(c *assemblyConfig) { c.memory = plan }
}

// WithReflectionAnchors points the reflection face of this assembly at the anchor record its watermark is read from: the store owns that record and answers the watermark the diagnostic reading reports.
func WithReflectionAnchors(path string) Option {
	return func(c *assemblyConfig) { c.reflectionAnchors = path }
}

// WithPlugins appends one builder of the run-level plugin instances every agent generation carries: an event-driven face attached here observes every commit of the run, whichever agent session committed it, exactly as a contributed instance observes the commits of its own agent.
func WithPlugins(build func(*Run) ([]plugin.Instance, error)) Option {
	return func(c *assemblyConfig) {
		if build == nil {
			return
		}
		c.pluginBuilders = append(c.pluginBuilders, build)
	}
}

// WithStateSlice appends one consumer's recoverable state to this assembly: the holder mounts on the run's state seam before the boot restore runs, through the same StateRegistry.Register a consumer mounts with after boot, so a
func WithStateSlice(holder state.Stateful) Option {
	return func(c *assemblyConfig) { c.stateSlices = append(c.stateSlices, holder) }
}

// 契约: docs/adr/0007-generation-scoped-runtime-plugin-lifecycle.md
// WithGenerationConsumer mounts one consumer on the generation-scoped registry of this assembly: the consumer answers the builder of its per-generation instance, the publication path rebuilds it for every candidate generation without naming the consumer, and the order the options are applied in is the order the registry builds.
func WithGenerationConsumer(reg state.GenRegistration) Option {
	return func(c *assemblyConfig) { c.genRegistrations = append(c.genRegistrations, reg) }
}

// GenerationFaces reports the per-generation native face of every declared agent of one generation.
type GenerationFaces = state.GenerationFaces[NativeAgent]

// WithGenerationFaces wires the source of the per-generation native face.
func WithGenerationFaces(source GenerationFaces) Option {
	return func(c *assemblyConfig) { c.genFaces = source }
}

type hostGenerationPort interface {
	bind(run *Run)
}

func withHostGenerationPorts(ports ...hostGenerationPort) Option {
	return func(c *assemblyConfig) { c.genPorts = append(c.genPorts, ports...) }
}

// WithExecManager attaches the execution resource ledger this assembly acquires through and explains its registered leases by: a declaration that grants the exec face acquires through this ledger under the monitor rhythm its own declaration fixes, and the blocker explanation read of the run reports each registration beside the retention facts the ledger records under its key.
func WithExecManager(manager *tagentexec.Manager) Option {
	mount := WithGenerationConsumer(tagentexec.GenRegistration(manager))
	return func(c *assemblyConfig) {
		c.execManager = manager
		if manager != nil {
			mount(c)
		}
	}
}

// GenerationConsumer is one consumer of the generation-scoped registry as the run reports it: the name its registration is keyed by, the frozen key its exclusive registration takes in one generation, and whether the generation the run serves carries that registration.
type GenerationConsumer = state.GenerationConsumer

// GenerationConsumers reports the consumers the generation-scoped registry rebuilds, in build order: the name each registration is keyed by beside the exclusive registration the served generation carries for it.
func (r *Run) GenerationConsumers(gen state.Generation) []GenerationConsumer {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	leases := append([]state.LeaseRef(nil), r.current.Leases...)
	reg := r.genRegistry
	r.mu.Unlock()
	if reg == nil {
		return nil
	}
	return reg.Consumers(gen, leases)
}

const generationRetireDimension = "generation-retire"

const generationRetirePrefix = "gen-retire:"

func generationRetireKey(gen state.Generation) event.EventID {
	return event.EventID(generationRetirePrefix + strconv.FormatUint(uint64(gen), 10))
}

func generationRetirementRecord(evt event.Event) bool {
	return strings.HasPrefix(string(evt.Key), generationRetirePrefix)
}

// 契约: docs/wiki/platform/org-hot-reload.md#apply-record
func (r *Run) recordGenerationRetirement(ctx context.Context, gen state.Generation) error {
	if r == nil || gen == 0 {
		return nil
	}
	number := strconv.FormatUint(uint64(gen), 10)
	summary := "generation " + number + " retired"
	evt := event.Event{
		Key:       generationRetireKey(gen),
		Type:      event.TypeConfigChange,
		Timestamp: time.Now().UTC(),
		Message:   model.Message{Role: model.RoleSystem, Content: summary},
		Meta: map[string]string{
			event.MetaKeyEventSummary:           summary,
			event.MetaKeyTriggerSource:          generationRetireDimension,
			event.MetaKeyConfigChangeDimension:  generationRetireDimension,
			event.MetaKeyConfigChangeGeneration: number,
		},
		Owner: r.generationOwner(),
	}
	if _, err := r.commitFrameworkFactChecked(ctx, evt); err != nil {
		return fmt.Errorf("tagent: record the retirement of generation %d: %w", gen, err)
	}
	return nil
}

func (r *Run) generationOwner() event.Address {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current.Plan.Declaration == nil {
		return event.Address{}
	}
	entry := strings.TrimSpace(r.current.Plan.Declaration.Entry)
	if entry == "" {
		return event.Address{}
	}
	return event.Address{AgentID: event.AgentID(entry)}
}

func (r *Run) convergeGenerationRetirements(ctx context.Context) error {
	current := state.Generation(r.publisher.Current().Generation)
	for gen := state.Generation(1); gen < current; gen++ {
		key := generationRetireKey(gen)
		r.mu.Lock()
		_, held := r.facts[key]
		tier := r.tier
		entry := entryOfDeclaration(r.current.Plan.Declaration)
		r.mu.Unlock()
		if held {
			continue
		}
		if tier != nil && tier.Segments != nil && entry != "" {
			if _, found, err := tier.Segments.GetEventInScope(ctx, durableapi.Framework(), key, memory.PartitionIDFromName(string(entry))); err != nil {
				return fmt.Errorf("tagent: read the retirement record of generation %d: %w", gen, err)
			} else if found {
				continue
			}
		}
		_, err := r.CommittedEvent(ctx, key)
		if err == nil {
			continue
		}
		if !errors.Is(err, ErrCommittedFactMissing) {
			return fmt.Errorf("tagent: read the retirement record of generation %d: %w", gen, err)
		}
		if err := r.recordGenerationRetirement(ctx, gen); err != nil {
			return err
		}
	}
	return nil
}

func (r *Run) trackGenerationConsumers(ctx context.Context, gen state.Generation, built state.GenInstances) error {
	resources := state.NewLeases()
	refs := make([]state.LeaseRef, 0, len(built))
	for _, consumer := range built {
		if consumer.Resources.Resources == nil {
			continue
		}
		refs = append(refs, resources.Register(generationLeaseKind, state.GenLeaseKey(gen, consumer.Name), consumer.Resources.Resources.ReleaseAll))
	}
	if len(refs) == 0 {
		return nil
	}
	r.mu.Lock()
	r.current.Leases = append(r.current.Leases, refs...)
	r.mu.Unlock()
	return r.publisher.TrackGeneration(ctx, gen, resources)
}

func (r *Run) installObserver(observer telemetryObserver) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.observer = observer
	r.mu.Unlock()
}

func (r *Run) observerInEffect() telemetryObserver {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.observer
}

func (r *Run) installGovernor(policy plugin.Governor) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.policy = policy
	r.mu.Unlock()
}

func (r *Run) governorInEffect() plugin.Governor {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.policy
}

// ExecState reports the retained state of one execution resource the ledger of this run holds: the lease deadline, the renewals observed after the acquiring call returned and the stop the resource was last seen under.
func (r *Run) ExecState(key tagentexec.ResourceKey) (tagentexec.Explanation, error) {
	if r == nil || r.execManager == nil {
		return tagentexec.Explanation{}, tagentexec.ErrUnwired
	}
	return r.execManager.Explain(key)
}

func (r *Run) execOwner(ctx context.Context) (tagentexec.Owner, bool) {
	if r == nil || r.admission == nil {
		return tagentexec.Owner{}, false
	}
	frame, ok := task.CallFrameFrom(ctx)
	if !ok || !frame.Address.IsComplete() {
		return tagentexec.Owner{}, false
	}
	taskID, ok := r.admission.Lookup(frame.Identity.DedupKey())
	if !ok || taskID == "" {
		return tagentexec.Owner{}, false
	}
	return tagentexec.Owner{Address: frame.Address, TaskID: taskID}, true
}

// ErrObservationUnwired reports an observation read attempted on a run assembled beside no storage tier: the face is refused by name rather than answered as an empty chain.
var ErrObservationUnwired = errors.New("tagent: the run is assembled beside no observable storage tier")

// ErrCommittedFactMissing reports a fact identity this run holds neither in its live ledger nor in the storage tier it was assembled over.
var ErrCommittedFactMissing = errors.New("tagent: the committed fact is not held by this run")

func (r *Run) establish(ctx context.Context, addr event.Address) error {
	if !addr.IsComplete() {
		return fmt.Errorf("tagent: the invocation address is incomplete: %v", addr)
	}
	r.mu.Lock()
	closing, established := r.closing, r.sites[addr]
	r.mu.Unlock()
	if closing {
		return agent.ErrShutdownRefused
	}
	if established {
		return nil
	}
	if _, err := r.store.Establish(ctx, addr, r.instance); err != nil {
		return err
	}
	if err := r.authority.GrantRead(ctx, r.inspector, addr); err != nil {
		return err
	}
	r.mu.Lock()
	r.sites[addr] = true
	r.mu.Unlock()
	return nil
}

// InjectEvent commits one explicit input event and wakes its address Consumer, exactly as Invoke does.
func (r *Run) InjectEvent(ctx context.Context, evt event.Event, invocationID event.InvocationID) (agent.Turn, event.EventID, error) {
	if !evt.Owner.IsComplete() {
		return agent.Turn{}, "", fmt.Errorf("tagent: the injected event address is incomplete: %v", evt.Owner)
	}
	if invocationID == "" && evt.InvocationID == "" {
		return agent.Turn{}, "", errors.New("tagent: the injected event carries no invocation identity")
	}
	if err := r.establish(ctx, evt.Owner); err != nil {
		return agent.Turn{}, "", err
	}
	if evt.Source.IsZero() {
		evt.Source = evt.Owner
	}
	if evt.Target.IsZero() {
		evt.Target = evt.Owner
	}
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now()
	}
	if evt.InvocationID == "" {
		evt.InvocationID = invocationID
	}
	evt.InstanceID = r.instance
	key, err := r.commitFactChecked(ctx, evt)
	if err != nil {
		return agent.Turn{}, "", fmt.Errorf("tagent: commit the injected event: %w", err)
	}
	turn, err := r.waitResident(ctx, evt.Owner, evt.InvocationID, []event.EventID{key})
	return turn, key, err
}

// CommitToSession commits one event into the fact chain of an explicit address, under a fresh invocation identity when the caller states none, and runs the target agent's own published pipeline over the fact exactly as any other commit of this run: an address the run cannot establish is refused by name.
func (r *Run) CommitToSession(ctx context.Context, addr event.Address, evt event.Event) (event.EventID, error) {
	key, err := r.commitOnly(ctx, addr, evt)
	if err != nil {
		return key, err
	}
	pipeline, err := r.factPipeline(addr.AgentID)
	if err != nil {
		return key, err
	}
	r.takePresentation(pipeline.After(ctx, key))
	return key, nil
}

func (r *Run) commitOnly(ctx context.Context, addr event.Address, evt event.Event) (event.EventID, error) {
	if err := r.establish(ctx, addr); err != nil {
		return "", err
	}
	if !evt.Owner.IsComplete() {
		evt.Owner = addr
	}
	if evt.Type == "" {
		return "", errors.New("tagent: the cross-session event carries no frozen type")
	}
	if evt.Owner.IsZero() {
		evt.Owner = addr
	}
	if evt.Source.IsZero() {
		evt.Source = addr
	}
	if evt.Target.IsZero() {
		evt.Target = addr
	}
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now()
	}
	evt.InstanceID = r.instance
	if evt.InvocationID == "" {
		evt.InvocationID = event.InvocationID(fmt.Sprintf("%s#delivery-%s", addr.SessionID, r.mintEventID()))
	}
	key, err := r.commitFactCheckedScoped(ctx, evt, durableapi.Session(addr))
	if err != nil {
		return "", fmt.Errorf("tagent: commit the cross-session event: %w", err)
	}
	return key, nil
}

// ActiveSessions reports the complete addresses this run has established, filtered by agent: the live bindings a cross-session delivery resolves against, ordered by agent and session so the same scene always answers the same list.
func (r *Run) ActiveSessions(agentID event.AgentID) []event.Address {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]event.Address, 0, len(r.sites))
	for addr := range r.sites {
		if !addr.IsComplete() {
			continue
		}
		if agentID != "" && addr.AgentID != agentID {
			continue
		}
		out = append(out, addr)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AgentID != out[j].AgentID {
			return out[i].AgentID < out[j].AgentID
		}
		return out[i].SessionID < out[j].SessionID
	})
	return out
}

// SessionFacts reports the facts of one session in the order they committed: the chain one address wrote, as the run holds it — the facts this process committed beside every fact the storage tier already held at assembly, both read through the one ledger.
func (r *Run) SessionFacts(addr event.Address) []event.Event {
	_ = r.ensureSessionAddressRestored(context.Background(), addr)
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]event.Event, 0, len(r.factOrder))
	for _, key := range r.factOrder {
		evt, held := r.facts[key]
		if !held || sessionOf(evt) != addr.SessionID {
			continue
		}
		if addr.AgentID != "" && agentOf(evt) != addr.AgentID {
			continue
		}
		copied := evt
		if evt.Meta != nil {
			copied.Meta = make(map[string]string, len(evt.Meta))
			for k, v := range evt.Meta {
				copied.Meta[k] = v
			}
		}
		out = append(out, copied)
	}
	return out
}

// DurableFactReader returns the read-only export face over this run's durable session chains.
func (r *Run) DurableFactReader() rl.FactReader {
	return durableFactReader{run: r}
}

type durableFactReader struct {
	run *Run
}

func (r durableFactReader) SessionFacts(ctx context.Context, addr event.Address) ([]event.Event, error) {
	facts := make([]event.Event, 0)
	if err := r.run.EachSessionFact(ctx, addr, func(fact event.Event) error {
		facts = append(facts, fact)
		return nil
	}); err != nil {
		return nil, err
	}
	return facts, nil
}

// CommittedFacts reports how many facts this run holds: the counter the metrics endpoint reports beside the turns and deliveries of the host.
func (r *Run) CommittedFacts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.countControlFactsLocked()
	return len(r.facts) - r.controlFacts
}

func (r *Run) countControlFactsLocked() {
	for _, key := range r.factOrder[r.controlScanned:] {
		if evt, held := r.facts[key]; held && generationRetirementRecord(evt) {
			r.controlFacts++
		}
	}
	r.controlScanned = len(r.factOrder)
}

// ReflectionGate reports the watermark gate of the generation in effect: the anchor store the reflection loop it mounted reads its consumed watermark from, and the store the assembly holds beside a generation that enables no meditation.
func (r *Run) ReflectionGate() meditation.WatermarkGate {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.watermark
}

func (r *Run) installWatermark(gate meditation.WatermarkGate) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.watermark = gate
	r.mu.Unlock()
}

type generationObserver struct {
	run *Run
}

var _ telemetryObserver = generationObserver{}

// Observe reports one committed fact to the observation face in effect.
func (o generationObserver) Observe(ctx context.Context, evt event.Event) error {
	face := o.run.observerInEffect()
	if face == nil {
		return nil
	}
	return face.Observe(ctx, evt)
}

func (r *Run) enableGenerationObservation() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.observationEnabled = true
	r.mu.Unlock()
}

func (r *Run) observationWired() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.observationEnabled
}

const hostGovernancePluginName = "host-governance"

type hostGovernancePlugin struct {
	run *Run
}

func (p hostGovernancePlugin) Name() string { return hostGovernancePluginName }

func (p hostGovernancePlugin) Material() plugin.Material {
	return plugin.Material{
		Reads:   plugin.PortCallRuling,
		Timing:  plugin.TimingPreSideEffect,
		Failure: plugin.FailClosed,
	}
}

func (p hostGovernancePlugin) Judge(pass plugin.CallPass) (plugin.Decision, error) {
	if p.run == nil {
		return plugin.Decision{Disposition: plugin.DispositionAllow, Risk: pass.Risk}, nil
	}
	governor := p.run.governorInEffect()
	if governor == nil {
		return plugin.Decision{Disposition: plugin.DispositionAllow, Risk: pass.Risk}, nil
	}
	return governor.Judge(pass)
}

func (r *Run) activeCallPipeline(ctx context.Context) (plugin.Pipeline, bool, error) {
	if r == nil {
		return plugin.Pipeline{}, false, nil
	}
	var agentID event.AgentID
	var site event.Address
	if frame, ok := task.CallFrameFrom(ctx); ok {
		site = frame.Address
		agentID = frame.Address.AgentID
	}
	var fallbackIssuer event.AgentID
	if site.IsComplete() && r.delegations != nil {
		fallbackIssuer, _ = r.delegations.IssuerOf(site)
	}
	r.mu.Lock()
	if agentID == "" {
		agentID = entryOfDeclaration(r.current.Plan.Declaration)
	}
	binding, published := r.current.Agents[agentID]
	if !published && fallbackIssuer != "" && fallbackIssuer != agentID {
		binding, published = r.current.Agents[fallbackIssuer]
	}
	if !published {
		if entry := entryOfDeclaration(r.current.Plan.Declaration); entry != "" && entry != agentID {
			binding, published = r.current.Agents[entry]
		}
	}
	instances := binding.Plugins
	r.mu.Unlock()
	if !published {
		return plugin.Pipeline{}, false, nil
	}
	hasGovernor := false
	for _, instance := range instances {
		if instance == nil || instance.Material().Reads != plugin.PortCallRuling {
			continue
		}
		if _, ok := instance.(plugin.Governor); !ok {
			continue
		}
		if _, isHost := instance.(hostGovernancePlugin); isHost && r.governorInEffect() == nil {
			continue
		}
		hasGovernor = true
		break
	}
	if !hasGovernor {
		return plugin.Pipeline{}, false, nil
	}
	pipeline, err := plugin.NewFlow(instances)
	if err != nil {
		return plugin.Pipeline{}, false, err
	}
	return pipeline, true, nil
}

func (r *Run) admissionRuling() task.Approver {
	return func(ctx context.Context, name string, jsonArgs []byte) (task.Ruling, error) {
		pipeline, ruled, err := r.activeCallPipeline(ctx)
		if err != nil {
			return task.Ruling{}, err
		}
		if ruled {
			pass, ok := plugin.CallPassFrom(ctx)
			if !ok {
				return task.Ruling{}, errors.New("tagent: the call carries no Before pass to rule over")
			}
			decision, err := pipeline.JudgeCall(ctx, pass)
			if err != nil {
				return task.Ruling{}, err
			}
			return decisionToRuling(decision), nil
		}
		if r.approver != nil {
			return r.approver(ctx, name, jsonArgs)
		}
		if r.enforcement == governance.EnforcementStrict {
			return denyWithoutApprover(ctx, name, jsonArgs)
		}
		return task.Ruling{Kind: task.RulingRun}, nil
	}
}

// ObservedEvents answers one query over the durable fact chain, independent of the runtime window and of any landing pass.
func (r *Run) ObservedEvents(ctx context.Context, opts memory.QueryOptions) ([]memory.EventReference, error) {
	r.mu.Lock()
	tier := r.tier
	r.mu.Unlock()
	if tier == nil {
		return nil, ErrObservationUnwired
	}
	return NewTierQuerySource(tier.Segments).QueryEvents(ctx, opts)
}

func (r *Run) factWindowQuery(ctx context.Context, opts memory.QueryOptions) ([]memory.EventReference, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := memory.NewMemoryEventQuery()
	r.mu.Lock()
	facts := make([]event.Event, 0, len(r.factOrder))
	for _, key := range r.factOrder {
		if evt, held := r.facts[key]; held {
			facts = append(facts, evt)
		}
	}
	r.mu.Unlock()
	for _, evt := range facts {
		record, held := eventRecordOf(evt)
		if !held {
			continue
		}
		if err := query.Store(ctx, record); err != nil {
			return nil, err
		}
	}
	return query.QueryEvents(ctx, opts)
}

func (r *Run) registeredPartitions() []int {
	r.mu.Lock()
	seen := make(map[int]bool, len(r.replays))
	partitions := make([]int, 0, len(r.replays))
	for addr := range r.replays {
		if addr.AgentID == "" {
			continue
		}
		partition := memory.PartitionIDFromName(string(addr.AgentID))
		if seen[partition] {
			continue
		}
		seen[partition] = true
		partitions = append(partitions, partition)
	}
	r.mu.Unlock()
	r.flight.fence().VisitDormantAddresses(func(addr event.Address) {
		if addr.AgentID == "" {
			return
		}
		partition := memory.PartitionIDFromName(string(addr.AgentID))
		if seen[partition] {
			return
		}
		seen[partition] = true
		partitions = append(partitions, partition)
	})
	sort.Ints(partitions)
	return partitions
}

// CommittedEvent reports the fact an identity names: the live fact of this process when it holds one, and otherwise the event the storage tier already committed.
func (r *Run) CommittedEvent(ctx context.Context, id event.EventID) (event.Event, error) {
	if id == "" {
		return event.Event{}, fmt.Errorf("%w: the identity is empty", ErrCommittedFactMissing)
	}
	r.mu.Lock()
	evt, held := r.facts[id]
	tier := r.tier
	r.mu.Unlock()
	if held {
		return evt, nil
	}
	if tier == nil {
		return event.Event{}, fmt.Errorf("%w: %s", ErrCommittedFactMissing, id)
	}
	stored, found, err := tier.Segments.GetEvent(ctx, id)
	if err != nil {
		return event.Event{}, err
	}
	if !found {
		return event.Event{}, fmt.Errorf("%w: %s", ErrCommittedFactMissing, id)
	}
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return event.Event{}, err
	}
	restored := body.Event()
	restored.Key = id
	return restored, nil
}

func eachCommittedEvent(ctx context.Context, tier *ledger.Tier, visit func(ledger.StoredEvent) error) error {
	return pkgcheckpoint.EachCommittedEvent(ctx, tier, visit)
}

// EachSessionFact streams the durable chain of one session in commit order: the cold-start read of a chain, which names every fact the session committed beside the window the live ledger still presents.
func (r *Run) EachSessionFact(ctx context.Context, addr event.Address, visit func(event.Event) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	tier := r.tier
	r.mu.Unlock()
	if tier == nil {
		for _, key := range r.factOrder {
			if err := ctx.Err(); err != nil {
				return err
			}
			evt, held := r.facts[key]
			if !held || sessionOf(evt) != addr.SessionID {
				continue
			}
			if addr.AgentID != "" && agentOf(evt) != addr.AgentID {
				continue
			}
			if err := visit(evt); err != nil {
				return err
			}
		}
		return nil
	}
	return eachCommittedEvent(ctx, tier, func(stored ledger.StoredEvent) error {
		body, err := memory.DecodeEventBody(stored.Body)
		if err != nil {
			return fmt.Errorf("tagent: replay the committed event %s: %w", stored.Key, err)
		}
		evt := body.Event()
		evt.Key = stored.Key
		if evt.Type == event.TypeCheckpoint {
			return nil
		}
		if sessionOf(evt) != addr.SessionID {
			return nil
		}
		if addr.AgentID != "" && agentOf(evt) != addr.AgentID {
			return nil
		}
		return visit(evt)
	})
}

type sessionSeed struct {
	projection *replay.ReplayProjection
	window     FoldWindow
}

type seedReport struct {
	Decoded     int
	Anchors     int
	Fallbacks   int
	Checkpoints int
	Landed      map[int]int64
}

func (r *Run) seedReplay(ctx context.Context, tier *ledger.Tier) (map[int]int64, error) {
	seeds, report, err := r.seedBootChains(ctx, tier)
	if err != nil {
		return nil, err
	}
	var order []event.Address
	for addr := range seeds {
		order = append(order, addr)
	}
	sort.Slice(order, func(i, j int) bool {
		if order[i].AgentID != order[j].AgentID {
			return order[i].AgentID < order[j].AgentID
		}
		return order[i].SessionID < order[j].SessionID
	})
	for _, addr := range order {
		seed := seeds[addr]
		if err := r.attachScopedReplay(addr, seed.window, seed.projection); err != nil {
			return nil, err
		}
	}
	if err := r.seedSites(ctx, order); err != nil {
		return nil, err
	}
	if err := r.seedSites(ctx, r.dormantAddressesSnapshot()); err != nil {
		return nil, err
	}
	if len(order) > 0 {
		r.attachNoticeFeed()
	}
	if drivers := r.StateRegistry().ObservationDrivers(); len(drivers) > 0 {
		assemblyInfo("tagent: the rebuild folded the state slices of the chains it replayed and drove none of the observation drivers %v", drivers)
	}
	return report.Landed, nil
}

func (r *Run) seedBootChains(ctx context.Context, tier *ledger.Tier) (map[event.Address]*sessionSeed, seedReport, error) {
	if !r.flight.fence().FullReplayOnBoot() {
		return r.seedAnchoredReplay(ctx, tier)
	}
	r.flight.fence().ResetBootReplay()
	seeds, landed, report, err := r.seedFullReplay(ctx, tier)
	if err != nil {
		return nil, report, err
	}
	report.Landed = landed
	return seeds, report, nil
}

func (r *Run) seedSites(ctx context.Context, order []event.Address) error {
	for _, addr := range order {
		if !addr.IsComplete() {
			continue
		}
		if err := r.establish(ctx, addr); err != nil {
			return fmt.Errorf("tagent: establish the session site %v the chain holds: %w", addr, err)
		}
	}
	return nil
}

type fullReplayPorts struct {
	run   *Run
	seeds map[event.Address]*sessionSeed
	order *[]event.Address
}

func (p fullReplayPorts) SeedFact(ctx context.Context, evt event.Event) error {
	return p.run.seedFact(ctx, evt)
}
func (p fullReplayPorts) AddressOf(evt event.Event) event.Address { return replayAddressOf(evt) }
func (p fullReplayPorts) AgentOf(evt event.Event) event.AgentID   { return agentOf(evt) }
func (p fullReplayPorts) DecodeProduct(evt event.Event) (event.CompressProduct, bool) {
	return compressProductOf(evt)
}
func (p fullReplayPorts) NoteProduct(prod event.CompressProduct) { p.run.compress.NoteProduct(prod) }
func (p fullReplayPorts) MapEntry(evt event.Event) (replay.ProjectionEntry, bool) {
	return mappedEntryOf(evt)
}
func (p fullReplayPorts) FoldEntry(ctx context.Context, addr event.Address, agentID event.AgentID, entry replay.ProjectionEntry) {
	seed, held := p.seeds[addr]
	if !held {
		p.run.mu.Lock()
		window := foldWindowOf(specOfLocked(p.run.current.Plan.Declaration, agentID))
		p.run.mu.Unlock()
		seed = &sessionSeed{projection: replay.NewReplayProjection(), window: window}
		p.seeds[addr] = seed
		*p.order = append(*p.order, addr)
	}
	seed.projection, _ = foldIntoProjection(ctx, seed.projection, entry, seed.window)
}
func (p fullReplayPorts) Warnf(format string, args ...any) { assemblyWarn(format, args...) }

func (r *Run) seedFullReplay(ctx context.Context, tier *ledger.Tier) (map[event.Address]*sessionSeed, map[int]int64, seedReport, error) {
	seeds := map[event.Address]*sessionSeed{}
	var order []event.Address
	products, landed, decoded, err := pkgcheckpoint.FullReplay(ctx, tier, fullReplayPorts{run: r, seeds: seeds, order: &order})
	report := seedReport{Decoded: decoded}
	if err != nil {
		return nil, nil, report, err
	}
	for _, addr := range order {
		seeds[addr].projection.RestoreProducts(products[addr])
	}
	return seeds, landed, report, nil
}

type anchorRef struct {
	key       event.EventID
	partition int
	seq       int64
	typ       string
	session   event.SessionID
	rangeKey  string
}

type anchorSlot struct {
	partition int
	session   event.SessionID
}

func (r *Run) bootIndexWalk(ctx context.Context, tier *ledger.Tier) ([]anchorRef, map[int]int64, error) {
	framework := r.checkpointCut(checkpointSliceProjection)
	var refs []anchorRef
	landed := map[int]int64{}
	r.flight.fence().CopyLandedOffsets(landed)
	if err := r.eachBootHotIndexNewestFirstUntil(ctx, tier, func(key event.EventID, partition int, seq int64, typ string, session event.SessionID) (bool, error) {
		ref := anchorRef{key: key, partition: partition, seq: seq, typ: typ, session: session}
		if seq > landed[partition] {
			landed[partition] = seq
		}
		if r.pastReplayCut(ref, framework) {
			refs = append(refs, ref)
		}
		return true, nil
	}); err != nil {
		return nil, nil, err
	}
	return refs, landed, nil
}

func (r *Run) seedAnchoredReplay(ctx context.Context, tier *ledger.Tier) (map[event.Address]*sessionSeed, seedReport, error) {
	report := seedReport{}
	refs, landed, err := r.bootIndexWalk(ctx, tier)
	if err != nil {
		return nil, report, err
	}
	report.Landed = landed
	seedsRestored := r.takeRestoredProjection()
	anchors := map[anchorSlot]int{}
	seen := map[anchorSlot]struct{}{}
	var order []anchorSlot
	for at, ref := range refs {
		if ref.session == "" {
			continue
		}
		slot := anchorSlot{partition: ref.partition, session: ref.session}
		if _, held := seen[slot]; !held {
			seen[slot] = struct{}{}
			order = append(order, slot)
		}
		if ref.typ == event.CompressProductType {
			if _, held := anchors[slot]; !held {
				anchors[slot] = at
			}
		}
	}
	restoredSlots := map[anchorSlot]struct{}{}
	for addr := range seedsRestored {
		slot := anchorSlot{partition: memory.PartitionIDFromName(string(addr.AgentID)), session: addr.SessionID}
		restoredSlots[slot] = struct{}{}
		if _, held := seen[slot]; !held {
			seen[slot] = struct{}{}
			order = append(order, slot)
		}
	}
	sort.Slice(order, func(i, j int) bool {
		if order[i].session != order[j].session {
			return order[i].session < order[j].session
		}
		return order[i].partition < order[j].partition
	})
	if err := r.seedConfigurationFacts(ctx, tier, refs, &report); err != nil {
		return nil, report, err
	}
	seeds := map[event.Address]*sessionSeed{}
	for _, slot := range order {
		session := slot.session
		seed := &sessionSeed{projection: replay.NewReplayProjection()}
		at, hasAnchor := anchors[slot]
		usable := false
		var tailProducts []event.CompressProduct
		if base, addr, held := restoredSeedOf(seedsRestored, slot); held && !hasAnchor {
			seed.window = r.foldWindowOfAgent(addr.AgentID)
			boundary, err := r.restoreSurvivorsInSlot(ctx, tier, slot, seed, base.survivors, slot.partition, &report)
			if err != nil {
				return nil, report, err
			}
			if err := r.seatChainFactsThePayloadOmits(ctx, tier, refs, slot, base.survivors, boundary, &report); err != nil {
				return nil, report, err
			}
			seed.projection = trimReplayProjection(ctx, seed.projection, seed.window)
			tailProducts, err = r.replayChainPastCut(ctx, tier, refs, slot, seed, boundary, "", &report)
			if err != nil {
				return nil, report, err
			}
			seed.projection.RestoreProducts(tailProducts)
			seeds[addr] = seed
			report.Checkpoints++
			usable = true
			hasAnchor = false
		}
		if hasAnchor {
			evt, product, survEntries, dec, ok, err := pkgcheckpoint.DecodeAnchorProduct(ctx, refs[at].key, refs[at].partition, session, func(callCtx context.Context, k event.EventID, p int) (ledger.StoredEvent, bool, error) {
				return r.getBootSlotEvent(callCtx, tier, slot, k, p)
			}, compressProductOf, assemblyWarn)
			report.Decoded += dec
			if err != nil {
				return nil, report, err
			}
			if ok {
				survivors := make([]anchorEntry, len(survEntries))
				for i, e := range survEntries {
					survivors[i] = anchorEntry{Key: e.Key, Type: e.Type, Summary: e.Summary, Content: e.Content, Time: e.Time.UnixMilli()}
				}
				addr := replayAddressOf(evt)
				if agent := agentOf(evt); agent != "" {
					seed.window = r.foldWindowOfAgent(agent)
				}
				positions, anchorBoundary, err := r.survivorPositionsInSlot(ctx, tier, slot, survivors, slot.partition)
				if err != nil {
					return nil, report, err
				}
				seamBoundary := int64(0)
				if base, _, restored := restoredSeedOf(seedsRestored, slot); restored {
					if _, seamBoundary, err = r.survivorPositionsInSlot(ctx, tier, slot, base.survivors, slot.partition); err != nil {
						return nil, report, err
					}
				}
				if err := r.seedAnchorSurvivors(ctx, tier, refs, slot, seamBoundary, anchorBoundary, refs[at].key, survivors, positions, seed, &report); err != nil {
					return nil, report, err
				}
				seed.projection = trimReplayProjection(ctx, seed.projection, seed.window)
				report.Anchors++
				seeds[addr] = seed
				tailProducts, err = r.replayChainPastCut(ctx, tier, refs, slot, seed, anchorBoundary, refs[at].key, &report)
				if err != nil {
					return nil, report, err
				}
				seed.projection.RestoreProducts(tailProducts)
				r.compress.NoteProduct(product)
				usable = true
			}
		}
		if !usable {
			report.Fallbacks++
			var fKeys []event.EventID
			var fSeqs []int64
			for _, ref := range refs {
				if ref.session == slot.session && ref.partition == slot.partition {
					fKeys = append(fKeys, ref.key)
					fSeqs = append(fSeqs, ref.seq)
				}
			}
			products, agent, err := pkgcheckpoint.ReplayFallbackSlot(ctx, fKeys, fSeqs, func(callCtx context.Context, k event.EventID) (event.CompressProduct, bool, event.AgentID, error) {
				return r.replayRefInSlot(callCtx, tier, slot, k, slot.partition, seed, &report)
			})
			if err != nil {
				return nil, report, err
			}
			seed.projection.RestoreProducts(products)
			seeds[event.Address{AgentID: agent, SessionID: session}] = seed
		}
	}
	return seeds, report, nil
}

func (r *Run) seedConfigurationFacts(ctx context.Context, tier *ledger.Tier, refs []anchorRef, report *seedReport) error {
	var keys []event.EventID
	var parts []int
	for _, ref := range refs {
		if ref.session == "" && ref.typ != event.TypeCheckpoint {
			keys = append(keys, ref.key)
			parts = append(parts, ref.partition)
		}
	}
	decoded, err := pkgcheckpoint.SeedConfigFacts(ctx, keys, parts, func(callCtx context.Context, k event.EventID, p int) (ledger.StoredEvent, bool, error) {
		return r.getBootSlotEvent(callCtx, tier, anchorSlot{}, k, p)
	}, r.seedFact)
	report.Decoded += decoded
	return err
}

func (r *Run) foldWindowOfAgent(agent event.AgentID) FoldWindow {
	r.mu.Lock()
	defer r.mu.Unlock()
	return foldWindowOf(specOfLocked(r.current.Plan.Declaration, agent))
}

func anchorEntriesToReplay(survivors []anchorEntry) ([]replay.ProjectionEntry, []event.EventID) {
	entries := make([]replay.ProjectionEntry, len(survivors))
	keys := make([]event.EventID, len(survivors))
	for i, s := range survivors {
		entries[i] = replay.ProjectionEntry{Key: s.Key, Type: s.Type, Summary: s.Summary, Content: s.Content, Time: time.UnixMilli(s.Time)}
		keys[i] = s.Key
	}
	return entries, keys
}

func slotRefsOf(refs []anchorRef, slot anchorSlot) ([]event.EventID, []int64) {
	var keys []event.EventID
	var seqs []int64
	for _, ref := range refs {
		if ref.session == slot.session && ref.partition == slot.partition && ref.typ != event.TypeCheckpoint {
			keys = append(keys, ref.key)
			seqs = append(seqs, ref.seq)
		}
	}
	return keys, seqs
}

func (r *Run) restoreSurvivorsInSlot(ctx context.Context, tier *ledger.Tier, slot anchorSlot, seed *sessionSeed, survivors []anchorEntry, partition int, report *seedReport) (int64, error) {
	entries, _ := anchorEntriesToReplay(survivors)
	boundary, decoded, err := pkgcheckpoint.RestoreSlotSurvivors(ctx, seed.projection, entries, func(callCtx context.Context, k event.EventID) (ledger.StoredEvent, bool, error) {
		return r.getBootSlotEvent(callCtx, tier, slot, k, partition)
	}, r.seedFact, mappedEntryOf)
	report.Decoded += decoded
	return boundary, err
}

func (r *Run) seatChainFactsThePayloadOmits(ctx context.Context, tier *ledger.Tier, refs []anchorRef, slot anchorSlot, survivors []anchorEntry, boundary int64, report *seedReport) error {
	_, sKeys := anchorEntriesToReplay(survivors)
	rKeys, rSeqs := slotRefsOf(refs, slot)
	return pkgcheckpoint.SeatOmittedSlotFacts(ctx, sKeys, rKeys, rSeqs, boundary, func(callCtx context.Context, k event.EventID) (event.Event, error) {
		return r.seedFactAtInSlot(callCtx, tier, slot, k, slot.partition, report)
	})
}

func (r *Run) replayChainPastCut(ctx context.Context, tier *ledger.Tier, refs []anchorRef, slot anchorSlot, seed *sessionSeed, boundary int64, skip event.EventID, report *seedReport) ([]event.CompressProduct, error) {
	rKeys, rSeqs := slotRefsOf(refs, slot)
	return pkgcheckpoint.ReplaySlotTail(ctx, rKeys, rSeqs, boundary, skip, func(callCtx context.Context, k event.EventID) (event.CompressProduct, bool, error) {
		p, ok, _, err := r.replayRefInSlot(callCtx, tier, slot, k, slot.partition, seed, report)
		return p, ok, err
	})
}

func (r *Run) seedAnchorSurvivors(ctx context.Context, tier *ledger.Tier, refs []anchorRef, slot anchorSlot, seamBoundary, anchorBoundary int64, skip event.EventID, survivors []anchorEntry, positions map[event.EventID]int64, seed *sessionSeed, report *seedReport) error {
	entries, _ := anchorEntriesToReplay(survivors)
	rKeys, rSeqs := slotRefsOf(refs, slot)
	return pkgcheckpoint.SeedSlotAnchor(ctx, seed.projection, entries, positions, rKeys, rSeqs, seamBoundary, anchorBoundary, skip, func(callCtx context.Context, k event.EventID) (event.Event, error) {
		return r.seedFactAtInSlot(callCtx, tier, slot, k, slot.partition, report)
	}, mappedEntryOf)
}

func (r *Run) survivorPositions(ctx context.Context, tier *ledger.Tier, survivors []anchorEntry, partition int) (map[event.EventID]int64, int64, error) {
	return r.survivorPositionsInSlot(ctx, tier, anchorSlot{partition: partition}, survivors, partition)
}

func (r *Run) survivorPositionsInSlot(ctx context.Context, tier *ledger.Tier, slot anchorSlot, survivors []anchorEntry, partition int) (map[event.EventID]int64, int64, error) {
	_, keys := anchorEntriesToReplay(survivors)
	return pkgcheckpoint.SurvivorPositions(ctx, keys, func(callCtx context.Context, k event.EventID) (ledger.StoredEvent, bool, error) {
		return r.getBootSlotEvent(callCtx, tier, slot, k, partition)
	})
}

func (r *Run) seedFactAtInSlot(ctx context.Context, tier *ledger.Tier, slot anchorSlot, key event.EventID, partition int, report *seedReport) (event.Event, error) {
	stored, held, err := r.getBootSlotEvent(ctx, tier, slot, key, partition)
	if err != nil {
		return event.Event{}, err
	}
	if !held {
		return event.Event{}, fmt.Errorf("%w: %s", ledger.ErrSegmentBodyMissing, key)
	}
	report.Decoded++
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return event.Event{}, fmt.Errorf("tagent: replay the committed event %s: %w", stored.Key, err)
	}
	evt := body.Event()
	evt.Key = stored.Key
	if err := r.seedFact(ctx, evt); err != nil {
		return event.Event{}, err
	}
	if evt.Type == event.CompressProductType {
		if product, stated := compressProductOf(evt); stated {
			r.compress.NoteProduct(product)
		}
	}
	return evt, nil
}

func (r *Run) replayRef(ctx context.Context, tier *ledger.Tier, key event.EventID, partition int, seed *sessionSeed, report *seedReport) (event.CompressProduct, bool, event.AgentID, error) {
	return r.replayRefInSlot(ctx, tier, anchorSlot{partition: partition}, key, partition, seed, report)
}

func (r *Run) replayRefInSlot(ctx context.Context, tier *ledger.Tier, slot anchorSlot, key event.EventID, partition int, seed *sessionSeed, report *seedReport) (event.CompressProduct, bool, event.AgentID, error) {
	stored, held, err := r.getBootSlotEvent(ctx, tier, slot, key, partition)
	if err != nil {
		return event.CompressProduct{}, false, "", err
	}
	if !held {
		return event.CompressProduct{}, false, "", fmt.Errorf("%w: %s", ledger.ErrSegmentBodyMissing, key)
	}
	report.Decoded++
	body, err := memory.DecodeEventBody(stored.Body)
	if err != nil {
		return event.CompressProduct{}, false, "", fmt.Errorf("tagent: replay the committed event %s: %w", stored.Key, err)
	}
	evt := body.Event()
	evt.Key = stored.Key
	if err := r.seedFact(ctx, evt); err != nil {
		return event.CompressProduct{}, false, "", err
	}
	if evt.Type == event.CompressProductType {
		product, stated := compressProductOf(evt)
		if stated {
			r.compress.NoteProduct(product)
		}
		return product, stated, agentOf(evt), nil
	}
	if seed.window.ContextWindow == 0 {
		if agent := agentOf(evt); agent != "" {
			seed.window = r.foldWindowOfAgent(agent)
		}
	}
	entry, ok := mappedEntryOf(evt)
	if !ok {
		return event.CompressProduct{}, false, agentOf(evt), nil
	}
	seed.projection, _ = foldIntoProjection(ctx, seed.projection, entry, seed.window)
	return event.CompressProduct{}, false, agentOf(evt), nil
}

func (r *Run) seedFact(ctx context.Context, evt event.Event) error {
	r.mu.Lock()
	if _, held := r.facts[evt.Key]; !held {
		r.facts[evt.Key] = evt
		r.factOrder = append(r.factOrder, evt.Key)
	}
	states := r.states
	r.mu.Unlock()
	if states == nil {
		return nil
	}
	if err := states.Reduce(ctx, evt); err != nil {
		return fmt.Errorf("tagent: fold the replayed fact %s into the state of its consumers: %w", evt.Key, err)
	}
	return nil
}

func eventRecordOf(evt event.Event) (memory.EventRecord, bool) {
	return pkgcheckpoint.EventRecordOf(evt, agentOf(evt))
}

const (
	inspectorSubject = state.Subject("tagent-assembly-inspector")
	projectionWindow = 8
)

// ErrMemoryDeclaration reports a memory declaration that cannot be merged into one storage tier and one semantic engine: a declaration that names half a storage tier, two agents that name different tiers or engines, an engine beside no tier at all, or a declaring agent that names no positive context window.
var ErrMemoryDeclaration = errors.New("tagent: the memory declaration is inconsistent")

// ErrMemoryEngine reports a semantic engine declaration the core cannot assemble: an unknown backend, a negative retrieval bound, or an embedding connection that does not name what its provider needs.
var ErrMemoryEngine = errors.New("tagent: the memory engine declaration is invalid")

const memoryEngineBackend = "memory"

// MemoryPlan is the merged memory declaration of one organization: the one storage tier every declaring agent shares and the one semantic engine its recall vocabulary generates embeddings under.
type MemoryPlan struct {
	storage  ledger.StorageConfig
	hasStore bool
	engine   *config.EngineSpec
	embedder memory.Embedder
	built    bool
}

// MemoryPlanOf merges every agent's memory declaration into the one plan the assembly opens, beside the storage section the document states at its top level.
func MemoryPlanOf(decl *config.Declaration, storageType, storageRoot string) (*MemoryPlan, error) {
	if decl == nil {
		return nil, fmt.Errorf("%w: the assembly carries no declaration", ErrMemoryDeclaration)
	}
	plan := &MemoryPlan{}
	declaredBy := ""
	engineBy := ""
	for _, spec := range decl.Agents {
		id := spec.ID
		entry := spec.Memory
		storageType := strings.TrimSpace(entry.Type)
		storagePath := strings.TrimSpace(entry.Path)
		storageDeclared := storageType != "" || storagePath != ""
		if storageDeclared && (storageType == "" || storagePath == "") {
			return nil, fmt.Errorf("%w: agent %q names half a storage tier (type and path are both required)", ErrMemoryDeclaration, id)
		}
		if storageDeclared {
			if spec.ContextWindow <= 0 {
				return nil, fmt.Errorf("%w: %s: an agent declaring a memory tier declares a positive context_window (the session context the chain folds under)", ErrMemoryDeclaration, memoryFieldPath(id))
			}
			candidate := storageTierOf(storageType, storagePath)
			if !plan.hasStore {
				plan.storage = candidate
				plan.hasStore = true
				declaredBy = id
			} else if !reflect.DeepEqual(plan.storage, candidate) {
				return nil, fmt.Errorf("%w: agents %q and %q name different storage tiers", ErrMemoryDeclaration, declaredBy, id)
			}
		}
		if declaresEngine(entry.Engine) {
			engine := entry.Engine
			if plan.engine == nil {
				plan.engine = &engine
				engineBy = id
			} else if *plan.engine != engine {
				return nil, fmt.Errorf("%w: agents %q and %q name different semantic engines", ErrMemoryDeclaration, engineBy, id)
			}
		}
	}
	topType := strings.TrimSpace(storageType)
	topRoot := strings.TrimSpace(storageRoot)
	if topType != "" {
		if plan.hasStore && (plan.storage.Type != ledger.StorageType(topType) || plan.storage.Root != topRoot) {
			return nil, fmt.Errorf("%w: the top-level storage disagrees with the memory tier agent %q declares", ErrMemoryDeclaration, declaredBy)
		}
		if !plan.hasStore {
			top := storageTierOf(topType, topRoot)
			plan.storage = top
			plan.hasStore = true
		}
	}
	if !plan.hasStore && plan.engine == nil {
		return nil, nil
	}
	if !plan.hasStore {
		return nil, fmt.Errorf("%w: the semantic engine requires a storage tier", ErrMemoryDeclaration)
	}
	if plan.engine != nil {
		if err := validateEngine(*plan.engine); err != nil {
			return nil, err
		}
	}
	return plan, nil
}

func storageTierOf(tierType, tierPath string) ledger.StorageConfig {
	return ledger.StorageConfig{Type: ledger.StorageType(tierType), Root: tierPath}
}

// Storage reports the storage tier the plan opens, or nil beside no tier.
func (p *MemoryPlan) Storage() *ledger.StorageConfig {
	if p == nil || !p.hasStore {
		return nil
	}
	cfg := p.storage
	return &cfg
}

// Engine reports the merged semantic engine, or nil beside no engine.
func (p *MemoryPlan) Engine() *config.EngineSpec {
	if p == nil {
		return nil
	}
	return p.engine
}

// Embedder reports the binding candidate queries call on demand: the core default implementation over the declared engine, built on the first call and cached so one run runs over one binding.
func (p *MemoryPlan) Embedder() (memory.Embedder, error) {
	if p == nil || p.engine == nil {
		return nil, nil
	}
	if p.built {
		return p.embedder, nil
	}
	built, err := embedder.New(p.engine.Embedding)
	if err != nil {
		return nil, err
	}
	p.embedder, p.built = built, true
	return built, nil
}

func (c *assemblyConfig) resolveMemory() error {
	if c.memory == nil {
		return nil
	}
	if c.storage == nil {
		c.storage = c.memory.Storage()
	}
	if c.embedder == nil {
		embedder, err := c.memory.Embedder()
		if err != nil {
			return err
		}
		c.embedder = embedder
	}
	return nil
}

func declaresEngine(engine config.EngineSpec) bool {
	return strings.TrimSpace(engine.Backend) != "" ||
		strings.TrimSpace(engine.Embedding.Provider) != "" ||
		strings.TrimSpace(engine.Embedding.Model) != "" ||
		strings.TrimSpace(engine.Embedding.APIKeyEnv) != "" ||
		engine.Embedding.Dimensions != 0 ||
		strings.TrimSpace(engine.Embedding.APIEndpoint) != ""
}

func validateEngine(engine config.EngineSpec) error {
	backend := strings.TrimSpace(engine.Backend)
	if backend == "" {
		return fmt.Errorf("%w: the engine names no backend", ErrMemoryEngine)
	}
	if backend != memoryEngineBackend {
		return fmt.Errorf("%w: backend %q is not a known engine backend", ErrMemoryEngine, backend)
	}
	if err := embedder.Validate(engine.Embedding); err != nil {
		return fmt.Errorf("%w: %w", ErrMemoryEngine, err)
	}
	return nil
}

// ErrModelLeaseMissing reports a model lease option naming no lease.
var ErrModelLeaseMissing = errors.New("tagent: the model lease option names no lease")

// ErrModelLeaseUndeclared reports a model lease naming an undeclared agent.
var ErrModelLeaseUndeclared = errors.New("tagent: the model lease names an agent the declaration does not declare")

// ErrModelChangeOwnerMissing reports a model change naming an agent without a mounted model lease.
var ErrModelChangeOwnerMissing = errors.New("tagent: the model change names an agent this run holds no model lease for")

// ErrModelChangeTargetMissing reports a model change naming no target version.
var ErrModelChangeTargetMissing = errors.New("tagent: the model change names no target version")

// ErrModelChangeUncommitted reports a model change fact that failed to commit.
var ErrModelChangeUncommitted = errors.New("tagent: the model change fact did not commit")

// ErrCaptureUnscoped reports a trajectory capture that cannot be scoped to one request view.
var ErrCaptureUnscoped = errors.New("tagent: the capture cannot be scoped to one request view")

type leaseState struct {
	lease   *rl.ModelLease
	rebuild func(version string) (model.Model, error)
	publish func(rl.ModelIdentity, model.Model) error
}

// ModelLeaseOption configures the model lease one agent is assembled with.
type ModelLeaseOption func(*leaseState)

// WithLeaseRebuild names the rebuild step a model configuration change runs: the step receives the version the change asks for and answers the model that version is installed as.
func WithLeaseRebuild(rebuild func(version string) (model.Model, error)) ModelLeaseOption {
	return func(state *leaseState) { state.rebuild = rebuild }
}

// WithModelLease attaches the model lease of one agent to this assembly: the agent's binding carries the lease's stable model handle instead of the model the host contributed, every committed model configuration change owned by the agent is consumed by the lease observer mounted on its pipeline, and the lease's rebuild-publication-installation order decides whether the requested version takes effect.
func WithModelLease(agentID event.AgentID, lease *rl.ModelLease, opts ...ModelLeaseOption) Option {
	return func(c *assemblyConfig) {
		if c.leases == nil {
			c.leases = map[event.AgentID]leaseState{}
		}
		held := leaseState{lease: lease}
		for _, opt := range opts {
			opt(&held)
		}
		c.leases[agentID] = held
	}
}

// WithCapture attaches the trajectory capture this assembly fixes each request view through, admits each observed attempt through and seals each turn through.
func WithCapture(capture rl.Capture) Option {
	return func(c *assemblyConfig) { c.capture = capture }
}

func declaresAgent(decl *config.Declaration, agentID event.AgentID) bool {
	for _, spec := range decl.Agents {
		if event.AgentID(spec.ID) == agentID {
			return true
		}
	}
	return false
}

func (r *Run) hasRecorder() bool {
	if r == nil || r.rlSampling == nil {
		return false
	}
	hasRecorder, _, _ := r.rlSampling.SamplingState()
	return hasRecorder
}

func (r *Run) captureScopeOf() rl.CaptureScope {
	if r == nil || r.rlSampling == nil {
		return nil
	}
	return r.rlSampling.CaptureScope()
}

func (r *Run) leaseOf(agentID event.AgentID) *leaseState {
	if r == nil || r.rlBinder == nil {
		return nil
	}
	lease, rebuild, publish, ok := r.rlBinder.LeaseEntry(agentID)
	if !ok {
		return nil
	}
	return &leaseState{lease: lease, rebuild: rebuild, publish: publish}
}

// servingModelFor resolves the active serving model for agentID with host model parameters applied.
func (r *Run) servingModelFor(agentID event.AgentID) (model.Model, bool) {
	r.mu.Lock()
	native, held := r.natives[agentID]
	r.mu.Unlock()
	lease := r.leaseOf(agentID)
	var serving model.Model
	switch {
	case lease != nil:
		serving = rl.NewLeaseModel(lease.lease)
	case held && native.Model != nil:
		serving = native.Model
	default:
		return nil, false
	}
	return withHostModelParams(serving, r.agentSpecOf(agentID)), true
}

type modelLeaseBinding struct {
	agent    event.AgentID
	held     leaseState
	observer *rl.LeaseObserver
}

func (r *Run) mountLeaseObservers() error {
	if r == nil || r.rlBinder == nil || r.rlWatchers == nil {
		return nil
	}
	for _, id := range r.rlBinder.LeaseAgentIDs() {
		held := r.leaseOf(id)
		if held == nil {
			continue
		}
		binding, err := r.buildModelLeaseBinding(id, *held)
		if err != nil {
			return err
		}
		r.rlWatchers.SetObserver(id, binding.observer)
	}
	return nil
}

func (r *Run) buildModelLeaseBinding(agentID event.AgentID, held leaseState) (modelLeaseBinding, error) {
	observer, err := rl.NewLeaseObserver(agentID, held.lease, runFacts{run: r}, r.rebuildLeaseModel(agentID), r.publishLease(agentID))
	if err != nil {
		return modelLeaseBinding{}, fmt.Errorf("tagent: mount the model lease observer of agent %q: %w", agentID, err)
	}
	return modelLeaseBinding{agent: agentID, held: held, observer: observer}, nil
}

func (r *Run) installModelLeases(bindings []modelLeaseBinding) {
	if r == nil || r.rlBinder == nil || len(bindings) == 0 {
		return
	}
	for _, binding := range bindings {
		r.rlBinder.BindLease(binding.agent, binding.held.lease, binding.held.rebuild, binding.held.publish, binding.observer, true)
	}
}

func (r *Run) rebuildLeaseModel(agentID event.AgentID) func(version string) (model.Model, error) {
	return func(version string) (model.Model, error) {
		held := r.leaseOf(agentID)
		if held == nil || held.rebuild == nil {
			return nil, fmt.Errorf("%w: no rebuild is attached for agent %q version %q", rl.ErrLeaseRebuildFailed, agentID, version)
		}
		return held.rebuild(version)
	}
}

func (r *Run) publishLease(agentID event.AgentID) func(rl.ModelIdentity, model.Model) error {
	return func(identity rl.ModelIdentity, rebuilt model.Model) error {
		if held := r.leaseOf(agentID); held != nil && held.publish != nil {
			return held.publish(identity, rebuilt)
		}
		if r != nil && r.rlAccount != nil {
			r.rlAccount.RecordPublication(identity)
		}
		return nil
	}
}

func (r *Run) mountCapture() error {
	if r == nil || r.rlSampling == nil {
		return nil
	}
	capAdapter, recAdapter, capFace, err := r.rlSampling.OpenSampling()
	if err != nil {
		if errors.Is(err, rl.ErrCaptureUnscoped) {
			return fmt.Errorf("%w: %T", ErrCaptureUnscoped, capFace)
		}
		return err
	}
	faces := make([]agent.Capture, 0, 2)
	if capAdapter != nil {
		faces = append(faces, capAdapter)
	}
	if recAdapter != nil {
		faces = append(faces, *recAdapter)
	}
	if len(faces) == 0 {
		return nil
	}
	r.loop.SetCapture(captureFaces(faces))
	return nil
}

type captureFaces []agent.Capture

// Snapshot fixes the view of one decision's request on every attached face.
func (f captureFaces) Snapshot(ctx context.Context, decisionID event.DecisionID, modelName, promptVersion string, visibleTools, visibleSkills []string, req model.Request) error {
	for _, face := range f {
		if err := face.Snapshot(ctx, decisionID, modelName, promptVersion, visibleTools, visibleSkills, req); err != nil {
			return err
		}
	}
	return nil
}

// Record admits one observed attempt on every attached face.
func (f captureFaces) Record(ctx context.Context, attemptID event.AttemptID, decisionID event.DecisionID, episodeID event.EpisodeID, outcome model.Outcome) error {
	for _, face := range f {
		if err := face.Record(ctx, attemptID, decisionID, episodeID, outcome); err != nil {
			return err
		}
	}
	return nil
}

// Seal closes every attached face: a seal refused by one face is reported rather than read as a completed capture of the turn.
func (f captureFaces) Seal(ctx context.Context) error {
	for _, face := range f {
		if err := face.Seal(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (r *Run) noteModelConfigurationChange(ctx context.Context, agentID event.AgentID, generation uint64, from, to string) (event.EventID, error) {
	held := r.leaseOf(agentID)
	if held == nil || held.lease == nil {
		return "", fmt.Errorf("%w: agent %q", ErrModelChangeOwnerMissing, agentID)
	}
	if to == "" {
		return "", fmt.Errorf("%w: agent %q", ErrModelChangeTargetMissing, agentID)
	}
	if from == "" {
		from = held.lease.CurrentVersion()
	}
	fact := event.ConfigChangeModelFor(agentID, generation, from, to, event.ModelReplacementResultRequested)
	if r.loop == nil {
		return "", fmt.Errorf("%w: agent %q", ErrModelChangeUncommitted, agentID)
	}
	key, commitErr := r.loop.CommitFactFor(ctx, agentID, fact.Event(time.Now().UTC()), durableapi.Framework())
	if commitErr != nil {
		return "", fmt.Errorf("tagent: commit the model configuration change of agent %q: %w", agentID, commitErr)
	}
	if key == "" {
		return "", fmt.Errorf("%w: agent %q", ErrModelChangeUncommitted, agentID)
	}
	return key, nil
}

func (r *Run) recordLeaseLoss(err error) {
	if r == nil || r.rlAccount == nil || err == nil {
		return
	}
	r.rlAccount.RecordLoss(err)
}

// LeasePublications reports the versions the model leases installed through this run's default publication entry, in installation order, as a copy the caller owns.
func (r *Run) LeasePublications() []rl.ModelIdentity {
	if r == nil || r.rlAccount == nil {
		return nil
	}
	publications, _ := r.rlAccount.LeaseRecords()
	return publications
}

// LeaseLosses reports the model configuration changes whose fact could not commit, as a copy the caller owns: a judgment that reached no ledger is named here rather than read as a move that happened.
func (r *Run) LeaseLosses() []error {
	if r == nil || r.rlAccount == nil {
		return nil
	}
	_, losses := r.rlAccount.LeaseRecords()
	return losses
}

type finalRoundChain struct{ run *Run }

var _ agent.FinalRoundChain = finalRoundChain{}

// AddressOf reports the (agent, session) address one committed fact belongs to; a fact this run holds no record of, and a fact naming no agent or no session, belongs to no chain.
func (c finalRoundChain) AddressOf(_ context.Context, id event.EventID) (event.Address, bool) {
	c.run.mu.Lock()
	evt, held := c.run.facts[id]
	c.run.mu.Unlock()
	if !held {
		return event.Address{}, false
	}
	addr := event.Address{AgentID: agentOf(evt), SessionID: sessionOf(evt)}
	return addr, addr.IsComplete()
}

// SegmentOf reports the segment one address flies, as one budget judgment reads it.
func (c finalRoundChain) SegmentOf(_ context.Context, addr event.Address) (agent.FinalRoundSegment, bool) {
	return c.run.finalRoundSegmentOf(addr)
}

// FileFinalRoundRequest files one judgment on the chain of the address whose budget it judged.
func (c finalRoundChain) FileFinalRoundRequest(ctx context.Context, addr event.Address, request event.FinalRoundRequest) error {
	return c.run.fileFinalRoundRequest(ctx, addr, request)
}

// finalRoundSegmentOf reports the segment one address flies, read as one budget
// judgment reads it: the facts committed past the last agent_output of that
// chain, the range the newest of them names, the tool rounds that range ran and
// the moment the earliest of them landed. The agent_output fact closes the
// segment before it, so the material a closed range produced is never judged as
// the material of the range in flight.
//
// The redline list (3 rules):
// MUST read the segment from the committed facts of the address alone.
// MUST answer no segment for an address beside no fact past its last agent_output.
// MUST NOT count a round the range did not run: only the call facts of the range in flight are rounds.
func (r *Run) finalRoundSegmentOf(addr event.Address) (agent.FinalRoundSegment, bool) {
	if !addr.IsComplete() {
		return agent.FinalRoundSegment{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return pkgcheckpoint.FinalRoundSegmentOf(r.factOrder, r.facts, addr, agentOf, sessionOf)
}

func (r *Run) fileFinalRoundRequest(ctx context.Context, addr event.Address, request event.FinalRoundRequest) error {
	if !addr.IsComplete() {
		return errors.New("tagent: the final round judgment names no agent address")
	}
	if request.ID == "" || request.Range == "" {
		return errors.New("tagent: the final round judgment names no identity")
	}
	r.mu.Lock()
	filed := r.finalRoundFiledLocked(request.Range)
	r.mu.Unlock()
	if filed {
		return nil
	}
	if _, err := r.commitFactChecked(ctx, finalRoundRequestEvent(addr, request, time.Now())); err != nil {
		if errors.Is(err, memory.ErrFactKeyConflict) {
			return nil
		}
		assemblyWarn("tagent: the final round judgment of range %s was not committed err=%v", request.Range, err)
	}
	return nil
}

func (r *Run) finalRoundFiledLocked(rangeID event.InvocationID) bool {
	for _, reason := range []string{string(agent.FinalRoundRounds), string(agent.FinalRoundBudget)} {
		if _, held := r.facts[event.FinalRoundRequestFor(rangeID, reason, 0, 0).ID]; held {
			return true
		}
	}
	return false
}

func finalRoundRequestEvent(addr event.Address, request event.FinalRoundRequest, at time.Time) event.Event {
	return pkgcheckpoint.FinalRoundRequestEvent(addr, request, at)
}

func (r *Run) finalRoundPolicyOf(agentID event.AgentID) agent.FinalRoundPolicy {
	r.mu.Lock()
	decl := r.current.Plan.Declaration
	r.mu.Unlock()
	if decl == nil {
		return agent.FinalRoundPolicy{}
	}
	if policy, held := agentFinalRoundPolicies(decl)[agentID]; held {
		return policy
	}
	return finalRoundPolicy(decl)
}
