package assembly

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/embedder"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/memory/search"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/query"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
	tagentexec "github.com/SpellingDragon/tagent/tool/exec"
	mcpgw "github.com/SpellingDragon/tagent/tool/mcp"
	"github.com/SpellingDragon/tagent/tool/subagent"

	trpctool "trpc.group/trpc-go/trpc-agent-go/tool"
)

// ErrHostConfigMissing reports a Boot call that names no configuration path.
var ErrHostConfigMissing = errors.New("tagent: the host names no configuration path")

// ErrHostAddressMissing reports an invocation that names no complete session address.
var ErrHostAddressMissing = errors.New("tagent: the invocation names no complete session address")

// ErrHostClosed reports an invocation or endpoint drive that reached a host whose close already began.
var ErrHostClosed = errors.New("tagent: the host is closed")

// ErrHostAgentUndeclared reports an invocation whose address names an agent the declaration does not declare.
var ErrHostAgentUndeclared = errors.New("tagent: the invocation names an agent the declaration does not declare")

// ErrHostInputMissing reports an invocation that carries no input message.
var ErrHostInputMissing = errors.New("tagent: the invocation carries no input message")

// ErrHostModelMissing reports a declared agent that carries no native model.
var ErrHostModelMissing = errors.New("tagent: the declared agent carries no native model")

// ErrHostStorageMissing reports a durable run assembled without any storage tier.
var ErrHostStorageMissing = errors.New("tagent: the assembly carries no storage tier")

// ErrDeclarationInvalid reports a declaration with no entry agent or no agent.
var ErrDeclarationInvalid = errors.New("tagent: the declaration names no entry agent or no agent")

// ErrFileFactCommit reports a static file fact that could not land on the fact store;
// a request boundary that meets it refuses the request before any model call.
var ErrFileFactCommit = errors.New("tagent: the static file fact did not commit")

// ErrRetrievalUnwired reports a run assembled beside no storage tier.
var ErrRetrievalUnwired = errors.New("tagent: the run carries no retrieval face (assembled beside no storage)")

// ErrDeliveryNotFound reports an approval or refusal that names no held delivery.
var ErrDeliveryNotFound = delivery.ErrDeliveryNotFound

// HeldDelivery describes one obligation parked for operator review.
type HeldDelivery = delivery.HeldDelivery

// MessageSender is the outbound message face the host delivers turn output
// through.
type MessageSender interface {
	Send(ctx context.Context, target event.Address, content string) error
}

// HostOption configures one Boot or Assemble call.
type HostOption func(*assemblyConfig)

// Option is the alias under which an embedded process configures Assemble.
type Option = HostOption

// assemblyConfig carries the options one assembly is built with.
type assemblyConfig struct {
	hostSender  MessageSender
	approver    task.Approver
	approvals   *approval.ApprovalManager
	storage     *ledger.StorageConfig
	factStore   durable.FactStore
	memoryIndex search.MemoryIndex
	embedder    memory.Embedder
	workDir     string
}

// WithSender attaches the outbound message face every turn output is delivered through.
func WithSender(sender MessageSender) HostOption {
	return func(c *assemblyConfig) { c.hostSender = sender }
}

// WithApprover attaches the approval ruling every call is admitted under.
func WithApprover(approve task.Approver) HostOption {
	return func(c *assemblyConfig) { c.approver = approve }
}

// WithApprovals attaches the approval book the governance risk table and the
// execution fuses park holds through.
func WithApprovals(approvals *approval.ApprovalManager) HostOption {
	return func(c *assemblyConfig) { c.approvals = approvals }
}

// WithStorage opens the named storage tier for this assembly.
func WithStorage(cfg ledger.StorageConfig) HostOption {
	return func(c *assemblyConfig) { c.storage = &cfg }
}

// WithFactStore attaches a caller-owned FactStore; assembly wraps it with durable.GuardFactStore.
func WithFactStore(store durable.FactStore) HostOption {
	return func(c *assemblyConfig) { c.factStore = store }
}

// WithMemoryIndex attaches a caller-owned MemoryIndex used for incremental indexing and recall queries.
func WithMemoryIndex(index search.MemoryIndex) HostOption {
	return func(c *assemblyConfig) { c.memoryIndex = index }
}

// WithEmbedder attaches the embedding binding the recall retrieval calls.
func WithEmbedder(embedder memory.Embedder) HostOption {
	return func(c *assemblyConfig) { c.embedder = embedder }
}

// NativeAgent is what the embedding process contributes for one declared
// agent: the native model the agent runs against and any native tools visible
// to it.
type NativeAgent struct {
	Model model.Model
	Tools []trpctool.CallableTool
}

// InvokeRequest is one invocation admitted at the assembly entry.
type InvokeRequest struct {
	InvocationID  event.InvocationID
	Address       event.Address
	Episode       event.EpisodeID
	TriggerSource string
	Input         []model.Message
	InputMeta     []map[string]string
}

// Run is the assembled static runtime: the single-layer fact store, the static
// binding table, the event loop, the task and delegation accounts, the
// checkpoint coordinator and the composed plugin pipelines.
type Run struct {
	mu       sync.Mutex
	wg       sync.WaitGroup
	ctx      context.Context
	cancel   context.CancelFunc
	instance event.InstanceID
	decl     *config.Declaration
	workDir  string

	cfg          *assemblyConfig
	store        durable.FactStore
	memIndex     search.MemoryIndex
	tier         *ledger.Tier
	ownsStore    bool
	taskRegistry *task.MemoryRegistry
	taskLedger   *agent.LedgerTasks
	delegator    *agent.Delegator
	checkpoint   *checkpoint.Consumer
	bindings     *state.Bindings
	loop         *agent.Loop
	consumers    *agent.Consumers
	slots        *state.Occupancy

	approvals          *approval.ApprovalManager
	approvalAgents     map[event.AgentID]bool
	deliveryAgents     map[event.AgentID]bool
	wakeTargets        map[event.AgentID]map[event.AgentID]bool
	reflectionSessions map[event.Address]bool
	recoveredTasks     []DiagnosticRecovery
	emb                memory.Embedder
	inlinePrompts      map[event.AgentID]string
	flows              []*plugin.Flow
	bgClosers          []func(context.Context) error
	deliveryConsumer   deliveryAccount
	ready              chan struct{}
	retryStop          chan struct{}

	mcpRegistry     *mcpgw.ServerRegistry
	mcpGateways     *mcpgw.Gateways
	execManager     *tagentexec.Manager
	subagentClosers []subagentCloser
	fileClosers     []io.Closer

	events        map[event.EventID]event.Event
	eventOrder    []event.EventID
	sites         map[event.Address]struct{}
	toolsMu       sync.Mutex
	toolCache     map[event.AgentID][]trpctool.Tool
	combinedFlows map[event.AgentID]*plugin.Flow
	projection    *query.Projection
	invSeq        atomic.Uint64
	closing       bool
	closed        bool
	closeOnce     sync.Once
	closeErr      error
	closeReport   agent.DrainReport
}

// Approvals returns the shared approval manager of this run, or nil when approval is not enabled.
func (r *Run) Approvals() *approval.ApprovalManager {
	if r == nil {
		return nil
	}
	return r.approvals
}

// storageConfigOf derives the single-layer storage configuration from the
// explicit WithStorage option or the declared agent memory sections.
func storageConfigOf(decl *config.Declaration, cfg *assemblyConfig) (ledger.StorageConfig, error) {
	if cfg != nil && cfg.storage != nil {
		out := *cfg.storage
		if out.Root != "" && !filepath.IsAbs(out.Root) && strings.TrimSpace(cfg.workDir) != "" {
			out.Root = filepath.Clean(filepath.Join(cfg.workDir, out.Root))
		}
		out.WriteRights = true
		return out, nil
	}
	var chosen ledger.StorageConfig
	found := false
	ordered := make([]config.AgentSpec, 0, len(decl.Agents))
	for _, spec := range decl.Agents {
		if spec.ID == decl.Entry {
			ordered = append(ordered, spec)
		}
	}
	for _, spec := range decl.Agents {
		if spec.ID != decl.Entry {
			ordered = append(ordered, spec)
		}
	}
	for _, spec := range ordered {
		tierType := strings.TrimSpace(spec.Memory.Type)
		root := strings.TrimSpace(spec.Memory.Path)
		if tierType == "" && root == "" {
			continue
		}
		if tierType == "" {
			tierType = string(ledger.StorageJournal)
		}
		if root != "" && !filepath.IsAbs(root) && cfg != nil && strings.TrimSpace(cfg.workDir) != "" {
			root = filepath.Clean(filepath.Join(cfg.workDir, root))
		}
		candidate := ledger.StorageConfig{
			Type:        ledger.StorageType(tierType),
			Root:        root,
			WriteRights: true,
		}
		if !found {
			chosen = candidate
			found = true
			continue
		}
		if chosen.Type != candidate.Type || chosen.Root != candidate.Root {
			return ledger.StorageConfig{}, fmt.Errorf("tagent: conflicting memory storage declarations (%s:%s vs %s:%s)",
				chosen.Type, chosen.Root, candidate.Type, candidate.Root)
		}
	}
	if found {
		return chosen, nil
	}
	return ledger.StorageConfig{Type: ledger.StorageMemory}, nil
}

// Assemble builds the static runtime of one declaration over the native models
// its embedding process contributes.
func Assemble(ctx context.Context, decl *config.Declaration, agents map[event.AgentID]NativeAgent, opts ...Option) (*Run, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if decl == nil {
		return nil, ErrHostConfigMissing
	}
	cfg := &assemblyConfig{workDir: "."}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	prepared, inlinePrompts, err := normalizeDeclaration(decl, cfg.workDir)
	if err != nil {
		return nil, err
	}
	baseDir, err := filepath.Abs(cfg.workDir)
	if err != nil {
		return nil, fmt.Errorf("tagent: resolve work dir %q: %w", cfg.workDir, err)
	}
	for _, spec := range prepared.Agents {
		id := event.AgentID(spec.ID)
		if id == "" || strings.TrimSpace(spec.Model) == "" {
			return nil, fmt.Errorf("%w: agent %q", ErrHostModelMissing, spec.ID)
		}
		native, ok := agents[id]
		if !ok || native.Model == nil {
			return nil, fmt.Errorf("%w: agent %q", ErrHostModelMissing, spec.ID)
		}
	}
	ids := agentIDsInOrder(prepared.Agents)
	topMounts := make([]config.PluginMount, 0, len(prepared.Plugins)+1)
	for _, mount := range prepared.Plugins {
		topMounts = append(topMounts, mount)
	}
	if cfg.hostSender != nil && !declaresMount(topMounts, moduleDelivery) {
		topMounts = append(topMounts, config.PluginMount{Name: moduleDelivery})
	}
	mergedByAgent := make(map[event.AgentID][]config.PluginMount, len(prepared.Agents))
	approvalAgents := make(map[event.AgentID]bool, len(prepared.Agents))
	deliveryAgents := make(map[event.AgentID]bool, len(prepared.Agents))
	reflectionSessions := make(map[event.Address]bool)
	entryID := event.AgentID(prepared.Entry)
	topMeditation := hasEnabledMount(topMounts, moduleMeditation)
	for _, spec := range prepared.Agents {
		id := event.AgentID(spec.ID)
		merged, mergeErr := config.MergePluginMounts(topMounts, spec.Plugins, spec.ContextWindow)
		if mergeErr != nil {
			return nil, fmt.Errorf("tagent: agent %q plugins: %w", spec.ID, mergeErr)
		}
		if id != entryID && topMeditation && !hasEnabledMount(spec.Plugins, moduleMeditation) {
			merged = withoutMount(merged, moduleMeditation)
		}
		mergedByAgent[id] = merged
		if hasEnabledMount(merged, moduleApproval) || (cfg.approvals != nil && !hasDisabledMount(spec.Plugins, moduleApproval)) {
			approvalAgents[id] = true
		}
		if hasEnabledMount(merged, moduleDelivery) {
			deliveryAgents[id] = true
		}
		if sessionName, ok := meditationSessionOf(merged); ok {
			reflectionSessions[event.Address{AgentID: id, SessionID: event.SessionID(sessionName)}] = true
		}
	}
	if cfg.approvals == nil {
		if _, ttlErr := sharedApprovalManager(nil, nil, mergedByAgent, ids); ttlErr != nil {
			return nil, ttlErr
		}
	}
	emb, err := embedderFor(prepared, cfg)
	if err != nil {
		return nil, err
	}
	var (
		rawStore  durable.FactStore
		tier      *ledger.Tier
		ownsStore bool
		cleanup   = func() {}
	)
	if cfg.factStore != nil {
		rawStore = cfg.factStore
	} else {
		storageCfg, storageErr := storageConfigOf(prepared, cfg)
		if storageErr != nil {
			return nil, storageErr
		}
		tier, storageErr = ledger.OpenTier(ctx, storageCfg)
		if storageErr != nil {
			return nil, storageErr
		}
		ownsStore = true
		cleanup = func() {
			_ = tier.Close()
		}
		rawStore = tier.Store
	}
	if rawStore == nil {
		cleanup()
		return nil, ErrHostStorageMissing
	}
	store := durable.GuardFactStore(rawStore)
	memIndex := cfg.memoryIndex
	if memIndex == nil {
		memIndex = search.NewStoreIndex(store, emb, search.NewRRFFusion())
	}

	approvals, err := sharedApprovalManager(store, cfg.approvals, mergedByAgent, ids)
	if err != nil {
		cleanup()
		return nil, err
	}

	runCtx, cancel := context.WithCancel(context.Background())
	r := &Run{
		cfg:                cfg,
		ctx:                runCtx,
		cancel:             cancel,
		instance:           newInstanceID(),
		decl:               prepared,
		workDir:            baseDir,
		store:              store,
		memIndex:           memIndex,
		tier:               tier,
		ownsStore:          ownsStore,
		slots:              state.NewOccupancy(),
		approvals:          approvals,
		approvalAgents:     approvalAgents,
		deliveryAgents:     deliveryAgents,
		wakeTargets:        wakeTargetsOf(prepared, mergedByAgent),
		reflectionSessions: reflectionSessions,
		emb:                emb,
		inlinePrompts:      inlinePrompts,
		combinedFlows:      map[event.AgentID]*plugin.Flow{},
		toolCache:          map[event.AgentID][]trpctool.Tool{},
		ready:              make(chan struct{}),
		events:             map[event.EventID]event.Event{},
		sites:              map[event.Address]struct{}{},
		mcpRegistry:        mcpgw.NewServerRegistry(),
	}
	assembled := false
	defer func() {
		if !assembled {
			r.cancel()
			_ = r.closeFlows(context.Background())
			cleanup()
		}
	}()

	r.taskRegistry = task.NewMemoryRegistry()
	r.taskLedger = agent.NewLedgerTasks(r.taskRegistry, task.NewMemoryAdmission(), r.commitTaskFact)

	var sender delivery.Sender
	if cfg.hostSender != nil {
		sender = cfg.hostSender
	}
	registry, err := buildModuleRegistry(store, sender, r)
	if err != nil {
		return nil, err
	}
	for _, spec := range prepared.Agents {
		id := event.AgentID(spec.ID)
		flow, buildErr := registry.BuildAll(ctx, r.moduleEnv(id), mountSpecs(mergedByAgent[id]))
		if buildErr != nil {
			return nil, buildErr
		}
		r.combinedFlows[id] = flow
		r.flows = append(r.flows, flow)
	}

	allConsumers := []plugin.StatefulConsumer{r.taskRegistry}
	seenSingleton := map[string]bool{}
	for _, id := range ids {
		flow := r.combinedFlows[id]
		if flow == nil {
			continue
		}
		for _, consumer := range flow.Consumers {
			name := consumer.Name()
			if name == moduleApproval || name == moduleDelivery {
				if seenSingleton[name] {
					continue
				}
				seenSingleton[name] = true
				allConsumers = append(allConsumers, consumer)
				continue
			}
			allConsumers = append(allConsumers, &scopedConsumer{name: name + "@" + string(id), agentID: id, inner: consumer})
		}
	}
	if r.approvals != nil && !seenSingleton[moduleApproval] {
		seenSingleton[moduleApproval] = true
		allConsumers = append(allConsumers, r.approvals)
	}
	cp, err := checkpoint.NewConsumer(store, allConsumers, checkpoint.WithFactObservers(r.indexCommittedFact))
	if err != nil {
		return nil, err
	}
	r.checkpoint = cp
	type factCommitterBinder interface {
		BindFactCommitter(func(context.Context, durable.FactRecord) (durable.CommittedFact, error))
	}
	fencedCommit := func(commitCtx context.Context, record durable.FactRecord) (durable.CommittedFact, error) {
		return cp.CommitFact(commitCtx, record.Header.Scope, record)
	}
	for _, consumer := range allConsumers {
		if binder, ok := consumer.(factCommitterBinder); ok {
			binder.BindFactCommitter(fencedCommit)
		}
	}
	if err := cp.RestoreAll(ctx); err != nil {
		return nil, err
	}
	if err := r.settleInterruptedTasks(ctx); err != nil {
		return nil, err
	}

	mcpBinder := mcpgw.NewBinder(r.mcpRegistry)
	if err := mcpBinder.Bind(ctx, declaredServersOf(prepared)); err != nil {
		return nil, err
	}
	r.mcpGateways = mcpgw.NewGateways(r.mcpRegistry, mcpgw.NewRegistryDiscovery())

	commonCallCap, uniformCallCap := uniformCallCapOf(prepared.Agents)
	proxy := &delegationProxy{}
	bindings, err := r.buildBindings(ctx, prepared, agents, cfg, proxy)
	if err != nil {
		return nil, err
	}
	r.bindings = bindings
	r.bindDeliveryFlow()

	delegator := agent.NewDelegator(r.taskLedger, bindings, r.instance)
	r.delegator = delegator
	proxy.delegate = delegator
	loop := agent.NewLoop(bindings, r.slots, r.instance, r.lookupFact)
	r.loop = loop
	loop.SetTaskLedger(r.taskLedger)
	loop.SetHistory(r)
	loop.SetRequestFace(r.requestBoundary)
	loop.SetFactCommitter(r.commitEventRecord)
	loop.SetAgentFinalRounds(finalRoundPolicies(prepared))
	if r.approvals != nil {
		loop.SetApprovalBook(&scopedApprovalBook{inner: r.approvals, allowed: r.approvalAgents})
	}
	if uniformCallCap {
		if commonCallCap > 0 {
			loop.SetFuseLimits(agent.FuseLimits{CallCap: commonCallCap})
		}
	} else {
		for _, spec := range prepared.Agents {
			loop.SetAgentFuseLimits(event.AgentID(spec.ID), agent.FuseLimits{CallCap: spec.MaxCallsPerResponse})
		}
	}
	delegator.SetResident(loop)
	r.consumers = agent.NewConsumers(loop, r.ctx, nil)
	loop.SetConsumers(r.consumers)
	loop.SetDeliveryPending(r.deliveryPending)

	r.projection = query.NewProjection(query.NewInventory(runReading{run: r}), 8)
	if r.deliveryConsumer != nil {
		r.retryStop = make(chan struct{})
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			ticker := time.NewTicker(25 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-r.retryStop:
					return
				case <-r.ctx.Done():
					return
				case now := <-ticker.C:
					_, _ = r.deliveryConsumer.RunDueRetries(r.ctx, now)
				}
			}
		}()
	}
	close(r.ready)
	assembled = true
	return r, nil
}

// uniformCallCapOf reports whether all declared agents share one MaxCallsPerResponse bound.
func uniformCallCapOf(specs []config.AgentSpec) (int, bool) {
	if len(specs) == 0 {
		return 0, true
	}
	first := specs[0].MaxCallsPerResponse
	for _, spec := range specs[1:] {
		if spec.MaxCallsPerResponse != first {
			return 0, false
		}
	}
	return first, true
}

// buildBindings constructs the immutable binding table of one declaration.
func (r *Run) buildBindings(ctx context.Context, decl *config.Declaration, agents map[event.AgentID]NativeAgent, cfg *assemblyConfig, proxy *delegationProxy) (*state.Bindings, error) {
	entries := make(map[event.AgentID]state.AgentBinding, len(decl.Agents))
	repos := map[event.AgentID]skillRepository{}
	modelTable := map[event.AgentID]model.Model{}
	byModelName := map[string]model.Model{}
	for _, spec := range decl.Agents {
		id := event.AgentID(spec.ID)
		native := agents[id]
		sampled := subagent.WithSampling(native.Model, subagent.Sampling{
			Temperature:     spec.Temperature,
			ThinkingEnabled: spec.ThinkingEnabled,
			ReasoningEffort: spec.ReasoningEffort,
			MaxTokens:       spec.MaxTokens,
		})
		modelTable[id] = sampled
		if _, held := byModelName[spec.Model]; !held {
			byModelName[spec.Model] = sampled
		}
	}
	for _, spec := range decl.Agents {
		id := event.AgentID(spec.ID)
		repo, err := skillRepositoryOf(r.workDir, spec)
		if err != nil {
			return nil, err
		}
		if repo.Repository != nil {
			repos[id] = repo
		}
	}
	for _, spec := range decl.Agents {
		id := event.AgentID(spec.ID)
		flow := r.combinedFlows[id]
		if cfg.approver != nil {
			flow = withCallHook(flow, approverCallHook(cfg.approver))
		}
		r.combinedFlows[id] = flow
	}
	for _, spec := range decl.Agents {
		id := event.AgentID(spec.ID)
		flow := r.combinedFlows[id]
		tools, err := r.buildAgentTools(ctx, decl, agents, spec, proxy, modelTable, byModelName, repos, map[event.AgentID]bool{})
		if err != nil {
			return nil, err
		}
		if flow != nil {
			for _, extra := range flow.Tools {
				appendToolUnique(&tools, extra)
			}
		}
		var promptSource state.PromptSource
		if r.inlinePrompts[id] == "" {
			promptSource = state.PromptSource{Files: append([]config.FileRef(nil), spec.Files...)}
		}
		entries[id] = state.AgentBinding{
			Model:        modelTable[id],
			Tools:        tools,
			Flow:         flow,
			PromptSource: promptSource,
		}
	}
	return state.NewBindings(entries)
}

// isClosing reports whether the close of this run has begun.
func (r *Run) isClosing() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closing || r.closed
}

// establish records the session site for one explicit address.
func (r *Run) establish(_ context.Context, addr event.Address) error {
	if !addr.IsComplete() {
		return ErrHostAddressMissing
	}
	r.mu.Lock()
	r.sites[addr] = struct{}{}
	r.mu.Unlock()
	return nil
}

// Invoke admits one invocation at the explicit address, wakes the resident
// consumption loop and waits for the segment that consumed the input to close.
func (r *Run) Invoke(ctx context.Context, req InvokeRequest) (agent.Turn, error) {
	if r == nil {
		return agent.Turn{}, ErrHostClosed
	}
	if err := ctx.Err(); err != nil {
		return agent.Turn{}, err
	}
	if r.isClosing() {
		return agent.Turn{}, ErrHostClosed
	}
	if !req.Address.IsComplete() {
		return agent.Turn{}, ErrHostAddressMissing
	}
	if _, err := r.bindings.Get(req.Address.AgentID); err != nil {
		return agent.Turn{}, fmt.Errorf("%w: %q", ErrHostAgentUndeclared, req.Address.AgentID)
	}
	if len(req.Input) == 0 {
		return agent.Turn{}, ErrHostInputMissing
	}
	if err := r.establish(ctx, req.Address); err != nil {
		return agent.Turn{}, err
	}
	invocation := req.InvocationID
	if invocation == "" {
		invocation = event.InvocationID(fmt.Sprintf("%s#inv-%d", req.Address.SessionID, r.invSeq.Add(1)))
	}
	trigger := strings.TrimSpace(req.TriggerSource)
	if trigger == "" {
		trigger = "user"
	}
	keys := make([]event.EventID, 0, len(req.Input))
	for i, msg := range req.Input {
		key := event.EventID(fmt.Sprintf("input-%s-%d", invocation, i))
		meta := map[string]string{
			event.MetaKeyTriggerSource: trigger,
			event.MetaKeyEventSummary:  summaryOf(msg),
		}
		if i < len(req.InputMeta) {
			for k, v := range req.InputMeta[i] {
				meta[k] = v
			}
		}
		evt := event.Event{
			Key:          key,
			Type:         event.TypeExternalInput,
			Timestamp:    time.Now(),
			Message:      msg,
			Meta:         meta,
			Owner:        req.Address,
			Source:       req.Address,
			Target:       req.Address,
			InvocationID: invocation,
			InstanceID:   r.instance,
			EpisodeID:    req.Episode,
		}
		if _, err := r.commitEvent(ctx, evt, durable.Scope{}); err != nil {
			return agent.Turn{}, err
		}
		keys = append(keys, key)
	}
	consumer := r.loop.WakeAddress(req.Address)
	if consumer == nil {
		return agent.Turn{}, ErrHostClosed
	}
	answer, err := consumer.WaitAnswer(ctx, keys)
	return answer.Turn, err
}

// Close validates req first, drains loops, background retries and subagent closers within deadline,
// checkpoints framework and all dirty/tracked scopes, then cancels lifecycle and releases resources.
func (r *Run) Close(ctx context.Context, req agent.CloseRequest) (agent.DrainReport, error) {
	if r == nil {
		return agent.DrainReport{}, ErrHostClosed
	}
	deadline, err := req.Resolve()
	if err != nil {
		return agent.DrainReport{}, err
	}
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.closing = true
		r.mu.Unlock()

		var unsettled []agent.UnsettledObligation
		var errs []error

		var stopped []string
		if r.loop != nil {
			stopped = r.loop.StopResidentsWithin(deadline)
		}
		for _, name := range stopped {
			unsettled = append(unsettled, agent.UnsettledObligation{Reason: "writer still open: " + name})
		}

		if r.retryStop != nil {
			close(r.retryStop)
		}
		waitDone := make(chan struct{})
		go func() {
			r.wg.Wait()
			close(waitDone)
		}()
		if remaining := time.Until(deadline); remaining > 0 {
			timer := time.NewTimer(remaining)
			select {
			case <-waitDone:
				timer.Stop()
			case <-timer.C:
				unsettled = append(unsettled, agent.UnsettledObligation{Reason: "delivery retry loop still open"})
			}
		} else {
			select {
			case <-waitDone:
			default:
				unsettled = append(unsettled, agent.UnsettledObligation{Reason: "delivery retry loop still open"})
			}
		}

		for _, closer := range r.subagentClosers {
			subDrainCtx, subCancel := context.WithDeadline(context.Background(), deadline)
			subErr := closer.CloseContext(subDrainCtx)
			subCancel()
			if subErr != nil {
				unsettled = append(unsettled, agent.UnsettledObligation{Reason: "subagent drain: " + subErr.Error()})
				if !errors.Is(subErr, context.DeadlineExceeded) && !errors.Is(subErr, context.Canceled) {
					errs = append(errs, subErr)
				}
			}
		}
		if r.delegator != nil {
			if pending := r.delegator.Pending(); pending > 0 {
				unsettled = append(unsettled, agent.UnsettledObligation{Reason: fmt.Sprintf("delegations still pending: %d", pending)})
			}
		}

		drained := len(unsettled) == 0
		cleanupCtx := ctx
		var cleanupCancel context.CancelFunc
		switch {
		case cleanupCtx == nil || cleanupCtx.Err() != nil:
			timeout := 5 * time.Second
			if !drained {
				timeout = 2 * time.Second
			}
			cleanupCtx, cleanupCancel = context.WithTimeout(context.Background(), timeout)
		case !drained:
			cleanupCtx, cleanupCancel = context.WithTimeout(context.Background(), 2*time.Second)
		}
		if cleanupCancel != nil {
			defer cleanupCancel()
		}

		r.cancel()
		if bgErr := r.stopBackground(cleanupCtx); bgErr != nil {
			errs = append(errs, bgErr)
		}
		if r.checkpoint != nil {
			scopes := r.checkpointScopesToFlush()
			for _, scope := range scopes {
				if cleanupErr := cleanupCtx.Err(); cleanupErr != nil {
					errs = append(errs, cleanupErr)
					break
				}
				if _, cpErr := r.checkpoint.CheckpointScope(cleanupCtx, scope); cpErr != nil {
					errs = append(errs, cpErr)
				}
			}
		}
		if flowErr := r.closeFlows(cleanupCtx); flowErr != nil {
			errs = append(errs, flowErr)
		}
		if r.execManager != nil {
			r.execManager.Close(cleanupCtx)
		}
		for _, closer := range r.fileClosers {
			if closer == nil {
				continue
			}
			_ = closer.Close()
		}
		if r.mcpRegistry != nil {
			if mcpErr := r.mcpRegistry.Close(); mcpErr != nil {
				errs = append(errs, mcpErr)
			}
		}
		if r.ownsStore && r.tier != nil {
			if tierErr := r.tier.Close(); tierErr != nil {
				errs = append(errs, tierErr)
			}
		}

		outcome := agent.CloseQuiesced
		if !drained {
			outcome = agent.CloseCut
		}
		report := agent.DrainReport{Outcome: outcome, Drained: drained, Unsettled: unsettled}
		r.mu.Lock()
		r.closed = true
		r.closeReport = report
		r.mu.Unlock()
		r.closeErr = errors.Join(errs...)
	})
	return r.closeReport, r.closeErr
}

// checkpointScopesToFlush returns Framework first followed by deduplicated tracked and dirty scopes in stable order.
func (r *Run) checkpointScopesToFlush() []durable.Scope {
	seen := map[durable.Scope]bool{durable.Framework(): true}
	var rest []durable.Scope
	r.mu.Lock()
	for addr := range r.sites {
		if addr.IsComplete() {
			scope := durable.Session(addr)
			if !seen[scope] {
				seen[scope] = true
				rest = append(rest, scope)
			}
		}
	}
	r.mu.Unlock()
	if r.checkpoint != nil {
		for _, scope := range r.checkpoint.DirtyScopes() {
			if scope.IsZero() || seen[scope] {
				continue
			}
			seen[scope] = true
			rest = append(rest, scope)
		}
	}
	sort.Slice(rest, func(i, j int) bool {
		ai, okI := rest[i].Address()
		aj, okJ := rest[j].Address()
		if okI && okJ {
			if ai.AgentID != aj.AgentID {
				return ai.AgentID < aj.AgentID
			}
			if ai.SessionID != aj.SessionID {
				return ai.SessionID < aj.SessionID
			}
		}
		return rest[i].String() < rest[j].String()
	})
	out := make([]durable.Scope, 0, 1+len(rest))
	out = append(out, durable.Framework())
	return append(out, rest...)
}

// closeFlows closes every composed flow once in reverse order.
func (r *Run) closeFlows(ctx context.Context) error {
	var errs []error
	seen := map[*plugin.Flow]bool{}
	for i := len(r.flows) - 1; i >= 0; i-- {
		flow := r.flows[i]
		if flow == nil || seen[flow] {
			continue
		}
		seen[flow] = true
		if err := flow.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Query serves one bounded immutable reading of the runtime inventory.
func (r *Run) Query(ctx context.Context, filter query.ListFilter) (query.Snapshot, error) {
	if r == nil || r.projection == nil {
		return query.Snapshot{}, ErrHostClosed
	}
	snapshot, _, err := r.projection.Snapshot(ctx, filter)
	return snapshot, err
}

// durableFactReader adapts the run's session fact read face to the RL fact
// reader port.
type durableFactReader struct {
	run *Run
}

// SessionFacts reports every committed event of one session in commit order.
func (d *durableFactReader) SessionFacts(ctx context.Context, addr event.Address) ([]event.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d == nil || d.run == nil {
		return nil, ErrHostClosed
	}
	return d.run.sessionEvents(addr), nil
}

// CommittedEvent reads one committed event by identity across the session
// scopes this run tracks.
func (r *Run) CommittedEvent(ctx context.Context, id event.EventID) (event.Event, error) {
	if evt, ok := r.lookupEvent(id); ok {
		return evt, nil
	}
	if r.store == nil {
		return event.Event{}, ErrRetrievalUnwired
	}
	for _, addr := range r.trackedAddresses(ctx) {
		rec, ok, err := r.store.Get(ctx, durable.Session(addr), id)
		if err != nil {
			return event.Event{}, err
		}
		if ok {
			if evt, decoded := eventOfRecord(rec); decoded {
				return evt, nil
			}
		}
	}
	return event.Event{}, fmt.Errorf("%w: %s", ErrCommittedFactMissing, id)
}

// ErrCommittedFactMissing reports an event identity the store does not hold.
var ErrCommittedFactMissing = errors.New("tagent: the committed fact is not held by this run")

// SessionFacts returns every committed event of one session address in commit
// order.
func (r *Run) SessionFacts(addr event.Address) []event.Event {
	return r.sessionEvents(addr)
}

// ActiveSessions returns the tracked and persisted business session addresses, excluding reflection sessions.
func (r *Run) ActiveSessions(agentID event.AgentID) []event.Address {
	return r.activeSessions(context.Background(), agentID)
}

// activeSessions returns tracked and persisted non-reflection session addresses under ctx.
func (r *Run) activeSessions(ctx context.Context, agentID event.AgentID) []event.Address {
	addrs := r.trackedAddresses(ctx)
	out := make([]event.Address, 0, len(addrs))
	for _, addr := range addrs {
		if agentID != "" && addr.AgentID != agentID {
			continue
		}
		if r.reflectionSessions[addr] {
			continue
		}
		out = append(out, addr)
	}
	return out
}

// isZeroEmbedding reports whether an embedding specification leaves all fields unset.
func isZeroEmbedding(spec config.EmbeddingSpec) bool {
	return strings.TrimSpace(spec.Provider) == "" &&
		strings.TrimSpace(spec.Model) == "" &&
		strings.TrimSpace(spec.APIKeyEnv) == "" &&
		spec.Dimensions == 0 &&
		strings.TrimSpace(spec.APIEndpoint) == ""
}

// embedderFor returns the explicitly provided embedder or builds one from the single declared memory engine.
func embedderFor(decl *config.Declaration, cfg *assemblyConfig) (memory.Embedder, error) {
	if cfg != nil && cfg.embedder != nil {
		return cfg.embedder, nil
	}
	var chosen config.EngineSpec
	found := false
	for _, spec := range decl.Agents {
		eng := spec.Memory.Engine
		eng.Backend = strings.TrimSpace(eng.Backend)
		eng.Embedding.Provider = strings.TrimSpace(eng.Embedding.Provider)
		eng.Embedding.Model = strings.TrimSpace(eng.Embedding.Model)
		eng.Embedding.APIKeyEnv = strings.TrimSpace(eng.Embedding.APIKeyEnv)
		eng.Embedding.APIEndpoint = strings.TrimSpace(eng.Embedding.APIEndpoint)
		if eng.Backend == "" && isZeroEmbedding(eng.Embedding) {
			continue
		}
		if !found {
			chosen = eng
			found = true
			continue
		}
		if chosen != eng {
			return nil, fmt.Errorf("tagent: conflicting memory engine declarations (%s/%s vs %s/%s)",
				chosen.Backend, chosen.Embedding.Model, eng.Backend, eng.Embedding.Model)
		}
	}
	if !found {
		return nil, nil
	}
	if isZeroEmbedding(chosen.Embedding) {
		if strings.EqualFold(chosen.Backend, "semantic") {
			return nil, fmt.Errorf("%w: memory.engine.backend %q requires embedding declaration", embedder.ErrEmbeddingDeclaration, chosen.Backend)
		}
		return nil, nil
	}
	if err := embedder.Validate(chosen.Embedding, decl.Providers); err != nil {
		return nil, err
	}
	return embedder.New(chosen.Embedding, decl.Providers)
}

// withoutMount returns mounts without any entry matching name.
func withoutMount(mounts []config.PluginMount, name string) []config.PluginMount {
	out := make([]config.PluginMount, 0, len(mounts))
	for _, mount := range mounts {
		if strings.TrimSpace(mount.Name) == name {
			continue
		}
		out = append(out, mount)
	}
	return out
}

// meditationSessionOf returns the reflection session name for an enabled meditation mount.
func meditationSessionOf(mounts []config.PluginMount) (string, bool) {
	for _, mount := range mounts {
		if mount.Disabled || strings.TrimSpace(mount.Name) != moduleMeditation {
			continue
		}
		if raw, ok := mount.With["session"].(string); ok && strings.TrimSpace(raw) != "" {
			return strings.TrimSpace(raw), true
		}
		return meditation.DefaultSession, true
	}
	return "", false
}

// recordBGCloser registers one background module stop hook invoked before final checkpoints.
func (r *Run) recordBGCloser(fn func(context.Context) error) {
	if r == nil || fn == nil {
		return
	}
	r.mu.Lock()
	r.bgClosers = append(r.bgClosers, fn)
	r.mu.Unlock()
}

// stopBackground stops all registered background module drivers in reverse order.
func (r *Run) stopBackground(ctx context.Context) error {
	r.mu.Lock()
	closers := append([]func(context.Context) error(nil), r.bgClosers...)
	r.mu.Unlock()
	var errs []error
	for i := len(closers) - 1; i >= 0; i-- {
		if err := closers[i](ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// CommittedFacts reports how many events this process committed.
func (r *Run) CommittedFacts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

// DurableFactReader reports the durable read face over the committed store.
func (r *Run) DurableFactReader() *durableFactReader {
	return &durableFactReader{run: r}
}

// trackedAddresses answers the active addresses known to the run, including those restored from the store.
func (r *Run) trackedAddresses(ctx context.Context) []event.Address {
	r.mu.Lock()
	seen := make(map[event.Address]bool, len(r.sites))
	out := make([]event.Address, 0, len(r.sites))
	for addr := range r.sites {
		seen[addr] = true
		out = append(out, addr)
	}
	r.mu.Unlock()
	if r.store != nil {
		if scopes, err := r.store.ListScopes(ctx); err == nil {
			for _, scope := range scopes {
				if addr, isSession := scope.Address(); isSession && !seen[addr] {
					seen[addr] = true
					out = append(out, addr)
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AgentID != out[j].AgentID {
			return out[i].AgentID < out[j].AgentID
		}
		return out[i].SessionID < out[j].SessionID
	})
	return out
}

// newInstanceID mints one runtime instance identity.
func newInstanceID() event.InstanceID {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return event.InstanceID(fmt.Sprintf("instance-%d", time.Now().UnixNano()))
	}
	return event.InstanceID("instance-" + hex.EncodeToString(raw[:]))
}

// summaryOf renders a short summary line of one input message.
func summaryOf(msg model.Message) string {
	text := strings.TrimSpace(msg.Content)
	runes := []rune(text)
	if len(runes) > 80 {
		text = string(runes[:80]) + "..."
	}
	if text == "" {
		return "message role=" + string(msg.Role)
	}
	return text
}

// declaresMount reports whether one mount list names a module.
func declaresMount(mounts []config.PluginMount, name string) bool {
	for _, mount := range mounts {
		if strings.TrimSpace(mount.Name) == name {
			return true
		}
	}
	return false
}

// hasEnabledMount reports whether one mount list enables a module.
func hasEnabledMount(mounts []config.PluginMount, name string) bool {
	for _, mount := range mounts {
		if !mount.Disabled && strings.TrimSpace(mount.Name) == name {
			return true
		}
	}
	return false
}

// hasDisabledMount reports whether one mount list explicitly disables a module.
func hasDisabledMount(mounts []config.PluginMount, name string) bool {
	for _, mount := range mounts {
		if mount.Disabled && strings.TrimSpace(mount.Name) == name {
			return true
		}
	}
	return false
}

// agentIDsInOrder answers the declared agent ids in declaration order.
func agentIDsInOrder(specs []config.AgentSpec) []event.AgentID {
	out := make([]event.AgentID, 0, len(specs))
	for _, spec := range specs {
		out = append(out, event.AgentID(spec.ID))
	}
	return out
}
