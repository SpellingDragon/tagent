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
	"github.com/SpellingDragon/tagent/memory"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	"github.com/SpellingDragon/tagent/runtime/checkpoint"
	"github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/query"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
	tagentexec "github.com/SpellingDragon/tagent/tool/exec"
	mcpgw "github.com/SpellingDragon/tagent/tool/mcp"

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
	hostSender MessageSender
	approver   task.Approver
	approvals  *approval.ApprovalManager
	storage    *ledger.StorageConfig
	embedder   memory.Embedder
	doc        *hostDocument
	promptDir  string
	workDir    string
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
	mu        sync.Mutex
	wg        sync.WaitGroup
	ctx       context.Context
	cancel    context.CancelFunc
	instance  event.InstanceID
	decl      *config.Declaration
	promptDir string
	workDir   string

	cfg           *assemblyConfig
	store         durable.FactStore
	tier          *ledger.Tier
	authority     *state.Authority
	inspector     state.Subject
	mailbox       *state.MemoryStore
	durableCommit *state.DurableCommit
	taskRegistry  *task.MemoryRegistry
	taskManager   *task.MemoryManager
	delegator     *agent.Delegator
	checkpoint    *checkpoint.Consumer
	bindings      *state.Bindings
	loop          *agent.Loop
	consumers     *agent.Consumers
	slots         *state.Occupancy

	runFlow          *plugin.Flow
	agentFlows       map[event.AgentID]*plugin.Flow
	flows            []*plugin.Flow
	deliveryConsumer deliveryAccount
	ready            chan struct{}
	retryStop        chan struct{}

	mcpRegistry *mcpgw.ServerRegistry
	mcpGateways *mcpgw.Gateways
	execManager *tagentexec.Manager
	fileClosers []io.Closer

	scopeLockMu   sync.Mutex
	scopeLocks    map[durable.Scope]*sync.Mutex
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

// storageConfigOf derives the single-layer storage configuration from the
// explicit WithStorage option or the declared agent memory sections.
func storageConfigOf(decl *config.Declaration, cfg *assemblyConfig) (ledger.StorageConfig, error) {
	if cfg != nil && cfg.storage != nil {
		out := *cfg.storage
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
	if strings.TrimSpace(decl.Entry) == "" || len(decl.Agents) == 0 {
		return nil, ErrDeclarationInvalid
	}
	cfg := &assemblyConfig{workDir: ".", promptDir: "."}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	for _, spec := range decl.Agents {
		id := event.AgentID(spec.ID)
		if id == "" || strings.TrimSpace(spec.Model) == "" {
			return nil, fmt.Errorf("%w: agent %q", ErrHostModelMissing, spec.ID)
		}
		native, ok := agents[id]
		if !ok || native.Model == nil {
			return nil, fmt.Errorf("%w: agent %q", ErrHostModelMissing, spec.ID)
		}
	}
	storageCfg, err := storageConfigOf(decl, cfg)
	if err != nil {
		return nil, err
	}
	tier, err := ledger.OpenTier(ctx, storageCfg)
	if err != nil {
		return nil, err
	}
	cleanup := func() {
		_ = tier.Close()
	}
	store := tier.Store
	if store == nil {
		cleanup()
		return nil, ErrHostStorageMissing
	}

	runCtx, cancel := context.WithCancel(context.Background())
	r := &Run{
		cfg:           cfg,
		ctx:           runCtx,
		cancel:        cancel,
		instance:      newInstanceID(),
		decl:          decl,
		promptDir:     cfg.promptDir,
		workDir:       cfg.workDir,
		store:         store,
		tier:          tier,
		authority:     state.NewAuthority(),
		inspector:     state.Subject("tagent.inspector"),
		slots:         state.NewOccupancy(),
		agentFlows:    map[event.AgentID]*plugin.Flow{},
		combinedFlows: map[event.AgentID]*plugin.Flow{},
		toolCache:     map[event.AgentID][]trpctool.Tool{},
		ready:         make(chan struct{}),
		scopeLocks:    map[durable.Scope]*sync.Mutex{},
		events:        map[event.EventID]event.Event{},
		sites:         map[event.Address]struct{}{},
		mcpRegistry:   mcpgw.NewServerRegistry(),
	}
	assembled := false
	defer func() {
		if !assembled {
			r.cancel()
			_ = r.closeFlows(context.Background())
			cleanup()
		}
	}()

	r.durableCommit = state.NewEmptyDurableCommit(store, nil)
	r.mailbox = state.NewMemoryStore(r.authority, r.durableCommit)
	r.taskRegistry = task.NewMemoryRegistry(r.durableCommit, task.NewMemoryAdmission())

	topMounts := make([]config.PluginMount, 0, len(decl.Plugins)+1)
	for _, mount := range decl.Plugins {
		topMounts = append(topMounts, mount)
	}
	if cfg.hostSender != nil && !declaresMount(topMounts, moduleDelivery) {
		topMounts = append(topMounts, config.PluginMount{Name: moduleDelivery})
	}
	var sender delivery.Sender
	if cfg.hostSender != nil {
		sender = cfg.hostSender
	}
	registry, err := buildModuleRegistry(store, sender, cfg.approvals)
	if err != nil {
		return nil, err
	}
	runFlow, err := registry.BuildAll(ctx, r.moduleEnv(event.AgentID(decl.Entry)), mountSpecs(topMounts))
	if err != nil {
		return nil, err
	}
	r.runFlow = runFlow
	r.flows = append(r.flows, runFlow)
	ordered := append([]config.AgentSpec(nil), decl.Agents...)
	for _, spec := range ordered {
		if len(spec.Plugins) == 0 {
			continue
		}
		id := event.AgentID(spec.ID)
		agentMounts := make([]config.PluginMount, 0, len(spec.Plugins))
		for _, mount := range spec.Plugins {
			agentMounts = append(agentMounts, mount)
		}
		flow, err := registry.BuildAll(ctx, r.moduleEnv(id), mountSpecs(agentMounts))
		if err != nil {
			r.cancel()
			r.closeFlows(context.Background())
			return nil, err
		}
		r.agentFlows[id] = flow
		r.flows = append(r.flows, flow)
	}
	r.bindDeliveryFlow()

	cp := checkpoint.NewConsumer(store)
	coreConsumers := []plugin.StatefulConsumer{r.durableCommit, state.NewMailboxConsumer(r.mailbox), r.taskRegistry}
	for _, consumer := range coreConsumers {
		if err := cp.Register(consumer); err != nil {
			r.cancel()
			r.closeFlows(context.Background())
			return nil, err
		}
	}
	for _, consumer := range runFlow.Consumers {
		if err := cp.Register(consumer); err != nil {
			r.cancel()
			r.closeFlows(context.Background())
			return nil, err
		}
	}
	ids := agentIDsInOrder(ordered)
	for _, id := range ids {
		flow := r.agentFlows[id]
		if flow == nil {
			continue
		}
		for _, consumer := range flow.Consumers {
			wrapped := &scopedConsumer{name: consumer.Name() + "@" + string(id), inner: consumer}
			if err := cp.Register(wrapped); err != nil {
				r.cancel()
				r.closeFlows(context.Background())
				return nil, err
			}
		}
	}
	r.checkpoint = cp
	if err := cp.RestoreAll(ctx); err != nil {
		r.cancel()
		r.closeFlows(context.Background())
		return nil, err
	}

	mcpBinder := mcpgw.NewBinder(r.mcpRegistry)
	if err := mcpBinder.Bind(ctx, declaredServersOf(decl)); err != nil {
		r.cancel()
		r.closeFlows(context.Background())
		return nil, err
	}
	r.mcpGateways = mcpgw.NewGateways(r.mcpRegistry, mcpgw.NewRegistryDiscovery())

	proxy := &delegationProxy{}
	bindings, err := r.buildBindings(ctx, decl, agents, cfg, proxy)
	if err != nil {
		r.cancel()
		r.closeFlows(context.Background())
		return nil, err
	}
	r.bindings = bindings

	r.taskManager = task.NewMemoryManager(r.taskRegistry, nil, task.WithEnvelopeDeliverer(r.deliverTaskNotice))
	delegator := agent.NewDelegator(&taskDelegation{registry: r.taskRegistry, manager: r.taskManager}, bindings, r.instance)
	r.delegator = delegator
	proxy.delegate = delegator
	loop := agent.NewLoop(bindings, r.slots, r.instance, r.lookupFact)
	r.loop = loop
	loop.SetHistory(r)
	loop.SetRequestFace(r.requestBoundary)
	loop.SetFactCommit(func(evt event.Event) (event.EventID, error) {
		return r.commitEvent(context.Background(), evt, durable.Scope{})
	})
	loop.SetFactCommitScoped(func(evt event.Event, scope durable.Scope) (event.EventID, error) {
		return r.commitEvent(context.Background(), evt, scope)
	})
	loop.SetAgentFinalRounds(finalRoundPolicies(decl))
	if cfg.approvals != nil {
		loop.SetApprovalBook(cfg.approvals)
	}
	if entrySpec, ok := specOf(decl, event.AgentID(decl.Entry)); ok && entrySpec.MaxCallsPerResponse > 0 {
		loop.SetFuseLimits(agent.FuseLimits{CallCap: entrySpec.MaxCallsPerResponse})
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

// buildBindings constructs the immutable binding table of one declaration.
func (r *Run) buildBindings(ctx context.Context, decl *config.Declaration, agents map[event.AgentID]NativeAgent, cfg *assemblyConfig, proxy *delegationProxy) (*state.Bindings, error) {
	entries := make(map[event.AgentID]state.AgentBinding, len(decl.Agents))
	repos := map[event.AgentID]skillRepository{}
	modelTable := map[event.AgentID]model.Model{}
	byModelName := map[string]model.Model{}
	for _, spec := range decl.Agents {
		id := event.AgentID(spec.ID)
		native := agents[id]
		modelTable[id] = native.Model
		if _, held := byModelName[spec.Model]; !held {
			byModelName[spec.Model] = native.Model
		}
	}
	for _, spec := range decl.Agents {
		id := event.AgentID(spec.ID)
		repo, err := skillRepositoryOf(cfg, r.promptDir, spec)
		if err != nil {
			return nil, err
		}
		if repo.Repository != nil {
			repos[id] = repo
		}
	}
	for _, spec := range decl.Agents {
		id := event.AgentID(spec.ID)
		flow := combineFlows(r.runFlow, r.agentFlows[id])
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
		entries[id] = state.AgentBinding{
			Model:        modelTable[id],
			Tools:        tools,
			Flow:         flow,
			PromptSource: state.PromptSource{Files: append([]config.FileRef(nil), spec.Files...)},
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

// establish creates the session site for one explicit address.
func (r *Run) establish(ctx context.Context, addr event.Address) error {
	if !addr.IsComplete() {
		return ErrHostAddressMissing
	}
	if err := r.authority.GrantRead(ctx, r.inspector, addr); err != nil {
		return err
	}
	if _, err := r.mailbox.Establish(ctx, addr, r.instance); err != nil {
		return err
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

// Close drains the resident loops inside the request budget, writes final
// framework and session checkpoints, closes every composed flow and releases
// the fact store and its write lock.
func (r *Run) Close(ctx context.Context, req agent.CloseRequest) (agent.DrainReport, error) {
	if r == nil {
		return agent.DrainReport{}, ErrHostClosed
	}
	r.closeOnce.Do(func() {
		deadline, err := req.Resolve()
		if err != nil {
			deadline = time.Now().Add(10 * time.Second)
		}
		r.mu.Lock()
		r.closing = true
		r.mu.Unlock()

		var stopped []string
		if r.loop != nil {
			stopped = r.loop.StopResidentsWithin(deadline)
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
			}
		} else {
			select {
			case <-waitDone:
			default:
			}
		}

		drained := len(stopped) == 0
		r.mu.Lock()
		sessions := make([]event.Address, 0, len(r.sites))
		for addr := range r.sites {
			if addr.IsComplete() {
				sessions = append(sessions, addr)
			}
		}
		r.mu.Unlock()
		sort.Slice(sessions, func(i, j int) bool {
			if sessions[i].AgentID != sessions[j].AgentID {
				return sessions[i].AgentID < sessions[j].AgentID
			}
			return sessions[i].SessionID < sessions[j].SessionID
		})

		r.cancel()
		cleanupCtx := ctx
		if cleanupCtx == nil {
			cleanupCtx = context.Background()
		}
		var cleanupCancel context.CancelFunc
		if !drained {
			cleanupCtx, cleanupCancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
		}
		if cleanupCancel != nil {
			defer cleanupCancel()
		}

		var errs []error
		if r.checkpoint != nil {
			scopes := make([]durable.Scope, 0, 1+len(sessions))
			scopes = append(scopes, durable.Framework())
			for _, addr := range sessions {
				scopes = append(scopes, durable.Session(addr))
			}
			for _, scope := range scopes {
				if !drained && cleanupCtx.Err() != nil {
					break
				}
				unlock := r.lockScope(scope)
				_, cpErr := r.checkpoint.CheckpointScope(cleanupCtx, scope)
				unlock()
				if cpErr != nil && drained {
					errs = append(errs, cpErr)
				}
			}
		}
		if flowErr := r.closeFlows(cleanupCtx); flowErr != nil && drained {
			errs = append(errs, flowErr)
		}
		if r.execManager != nil {
			r.execManager.Close(cleanupCtx)
		}
		for _, closer := range r.fileClosers {
			if closer == nil {
				continue
			}
			if ctxCloser, ok := closer.(interface{ CloseContext(context.Context) error }); ok {
				_ = ctxCloser.CloseContext(cleanupCtx)
			} else {
				_ = closer.Close()
			}
		}
		if r.mcpRegistry != nil {
			if mcpErr := r.mcpRegistry.Close(); mcpErr != nil && drained {
				errs = append(errs, mcpErr)
			}
		}
		if r.tier != nil {
			if tierErr := r.tier.Close(); tierErr != nil && drained {
				errs = append(errs, tierErr)
			}
		}

		outcome := agent.CloseQuiesced
		if !drained {
			outcome = agent.CloseCut
		}
		report := agent.DrainReport{Outcome: outcome, Drained: drained}
		for _, name := range stopped {
			report.Unsettled = append(report.Unsettled, agent.UnsettledObligation{Reason: "writer still open: " + name})
		}
		r.mu.Lock()
		r.closed = true
		r.closeReport = report
		r.mu.Unlock()
		r.closeErr = errors.Join(errs...)
	})
	return r.closeReport, r.closeErr
}

// closeFlows closes every composed flow once.
func (r *Run) closeFlows(ctx context.Context) error {
	var errs []error
	for i := len(r.flows) - 1; i >= 0; i-- {
		if r.flows[i] == nil {
			continue
		}
		if err := r.flows[i].Close(ctx); err != nil {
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

// ActiveSessions returns the tracked session addresses, optionally narrowed by
// agent identity.
func (r *Run) ActiveSessions(agentID event.AgentID) []event.Address {
	r.mu.Lock()
	out := make([]event.Address, 0, len(r.sites))
	for addr := range r.sites {
		if agentID != "" && addr.AgentID != agentID {
			continue
		}
		out = append(out, addr)
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].AgentID != out[j].AgentID {
			return out[i].AgentID < out[j].AgentID
		}
		return out[i].SessionID < out[j].SessionID
	})
	return out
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
	if lister, ok := r.store.(ledger.ScopeLister); ok {
		if scopes, err := lister.ListScopes(ctx); err == nil {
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

// agentIDsInOrder answers the declared agent ids in declaration order.
func agentIDsInOrder(specs []config.AgentSpec) []event.AgentID {
	out := make([]event.AgentID, 0, len(specs))
	for _, spec := range specs {
		out = append(out, event.AgentID(spec.ID))
	}
	return out
}
