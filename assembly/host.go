// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
package assembly

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SpellingDragon/tagent/api/config"
	"github.com/SpellingDragon/tagent/api/durable"
	"github.com/SpellingDragon/tagent/api/event"
	"github.com/SpellingDragon/tagent/api/model"
	"github.com/SpellingDragon/tagent/api/plugin"
	"github.com/SpellingDragon/tagent/features/evolution"
	"github.com/SpellingDragon/tagent/features/evolution/governance"
	"github.com/SpellingDragon/tagent/features/evolution/meditation"
	"github.com/SpellingDragon/tagent/features/rl"
	"github.com/SpellingDragon/tagent/features/telemetry"
	"github.com/SpellingDragon/tagent/memory/ledger"
	"github.com/SpellingDragon/tagent/runtime/agent"
	pkgdelivery "github.com/SpellingDragon/tagent/runtime/delivery"
	"github.com/SpellingDragon/tagent/runtime/state"
	"github.com/SpellingDragon/tagent/runtime/task"
	"github.com/SpellingDragon/tagent/runtime/task/approval"
	tagentexec "github.com/SpellingDragon/tagent/tool/exec"

	trpclog "trpc.group/trpc-go/trpc-agent-go/log"
	fmetric "trpc.group/trpc-go/trpc-agent-go/telemetry/metric"
	ftrace "trpc.group/trpc-go/trpc-agent-go/telemetry/trace"
)

// ErrHostConfigMissing reports a Boot call that names no configuration path: the host has no document to read, so no runtime is assembled.
var ErrHostConfigMissing = errors.New("tagent: the host names no configuration path")

// ErrHostSenderMissing reports a host that admits an invocation or a drive at the user address beside no outbound message sender: the turn would produce output nothing can deliver, so the run is refused by name.
var ErrHostSenderMissing = errors.New("tagent: the host carries no outbound message sender")

// ErrHostMeditationToolMisplaced reports a document whose reflection would deliver through a face it does not carry: an independent curation agent that enables meditation with a declared deliver_to white list but declares no send tool could never write its delivery, so the boot refuses it by name.
var ErrHostMeditationToolMisplaced = meditation.ErrToolMisplaced

// ErrHostAddressMissing reports an invocation that names no complete session address: the runtime is driven at an explicit address and never at a most-recent one.
var ErrHostAddressMissing = errors.New("tagent: the invocation names no complete session address")

// ErrHostClosed reports an invocation or endpoint drive that reached a host whose close already began.
var ErrHostClosed = errors.New("tagent: the host is closed")

// ErrHostAgentUndeclared reports an invocation whose address names an agent the declaration in effect does not declare: a generation that removed an agent answers new input at that address by name, while every fact the agent already committed stays on the chain and no cancellation is invented for it.
var ErrHostAgentUndeclared = errors.New("tagent: the invocation names an agent the published organization does not declare")

// ErrHostNoActiveSession reports a task request arriving before any user turn: the endpoint carries no session identity of its own, so it drives the one session the host admitted last.
var ErrHostNoActiveSession = errors.New("tagent: no user session has been admitted yet")

// ErrHostUnauthenticated reports a task request whose subject did not authenticate: a configured credential must arrive as a bearer token, and a face beside no credential admits the loopback peer only.
var ErrHostUnauthenticated = errors.New("tagent: the task request is not authenticated")

// ErrHostEmptyTask reports a task request whose messages carry no user content: a turn reads user input only, so the request is refused by name.
var ErrHostEmptyTask = errors.New("tagent: the task request carries no user message")

// ErrDeliveryNotFound reports an approval or refusal that names no held delivery: no hold was issued under that identity, or a decision already consumed it.
var ErrDeliveryNotFound = pkgdelivery.ErrDeliveryNotFound

// MessageSender is the outbound message face the host delivers turn output
// through: one body, one explicit address, and the delivery outcome reported
// to the caller.
//
// The redline list (3 rules):
// MUST deliver the body to the explicit address the host names.
// MUST NOT resolve a target from a most-recent session or from the body.
// MUST NOT report a refused delivery as a delivered one.
type MessageSender interface {
	Send(ctx context.Context, target event.Address, content string) error
}

type hostDeliveryMeter struct {
	sender   MessageSender
	accepted atomic.Uint64
}

// Send delivers one body through the wrapped face and counts the accepted delivery.
func (m *hostDeliveryMeter) Send(ctx context.Context, target event.Address, content string) error {
	if err := m.sender.Send(ctx, target, content); err != nil {
		return err
	}
	m.accepted.Add(1)
	return nil
}

func (m *hostDeliveryMeter) acceptedCount() uint64 {
	if m == nil {
		return 0
	}
	return m.accepted.Load()
}

// HostOption configures one Boot call.
type HostOption func(*assemblyConfig)

// WithSender attaches the outbound message face every turn output of the host is delivered through.
func WithSender(sender MessageSender) HostOption {
	return func(c *assemblyConfig) { c.hostSender = sender }
}

// WithDeliveryRuler attaches the review plugin's delivery face: the host rules every outbound body through it before the sender is called.
func WithDeliveryRuler(ruler plugin.DeliveryRuler) HostOption {
	return func(c *assemblyConfig) { c.deliveryRuler = ruler }
}

type hostNativeBuilder func(context.Context, *hostDocument, event.AgentID) (NativeAgent, error)

// Host is the assembled runtime of one host document: the run the entry drives, the scheduled reflection beside it and the two loopback endpoints a supervisor and an inbound channel reach.
type Host struct {
	ctx              context.Context
	cancel           context.CancelFunc
	run              *Run
	entry            event.AgentID
	sender           MessageSender
	deliveries       *hostDeliveryMeter
	deliveryRuler    plugin.DeliveryRuler
	deliveryAccounts map[event.SessionID]*deliveryAccount
	heldSeq          uint64
	restoredDelivery bool
	deliveryClaims   map[string]bool
	retries          *deliveryConsumer
	restoredRedrives map[string]deliverySliceRetry
	deliveryBackoff  time.Duration
	deliveryLog      durable.FactLog

	configPath string
	doc        *hostDocument
	natives    map[event.AgentID]NativeAgent
	nativeFor  hostNativeBuilder
	models     *hostModelBuilder
	capture    *rl.TrajectoryCapture
	specs      *genHostSpecs
	shared     *hostModels
	faces      *hostFaces

	face          *hostFace
	meditation    *generationReflection
	settle        *SettleDriver
	consumers     *agent.Consumers
	execManager   *tagentexec.Manager
	execWG        sync.WaitGroup
	telemetryStop func(context.Context) error

	reloadMu       sync.Mutex
	mu             sync.Mutex
	lastAddr       event.Address
	userAddresses  map[event.SessionID]event.Address
	userTurns      map[event.Address]int
	noticeAccounts map[event.EventID]settleBarrier
	invocations    uint64
	closed         bool
	halted         bool
	closeReport    agent.DrainReport
	closeErr       error
}

var (
	_ func(string, ...HostOption) (*Host, error)                                  = Boot
	_ func(MessageSender) HostOption                                              = WithSender
	_ func(plugin.DeliveryRuler) HostOption                                       = WithDeliveryRuler
	_ func(task.Approver) HostOption                                              = WithApprover
	_ func(state.Governance) HostOption                                           = WithGovernance
	_ func(*Host, context.Context, InvokeRequest) (agent.Turn, error)             = (*Host).Invoke
	_ func(*Host, context.Context) error                                          = (*Host).Close
	_ func(*Host, context.Context, agent.CloseRequest) (agent.DrainReport, error) = (*Host).Quiesce
	_ func(*Host) agent.DrainReport                                               = (*Host).CloseReport
	_ func(*Host) *Run                                                            = (*Host).Run
	_ func(*Host) string                                                          = (*Host).FaceAddr
	_ func(*Host, context.Context) (hostReloadReport, error)                      = (*Host).Reload
)

const hostApprovalsDir = "approvals"

const reflectionAnchorsDir = "reflection-anchors"

const (
	hostGCTraceEnv     = "TAGENT_GCTRACE"
	hostGCTraceSetting = "gctrace=1"
)

func newHostClient(specs *genHostSpecs) *http.Client {
	return &http.Client{Transport: &hostTimeoutTransport{base: http.DefaultTransport, timeout: specs.timeout}}
}

type hostTimeoutTransport struct {
	base    http.RoundTripper
	timeout func() time.Duration
}

// RoundTrip runs one request under the timeout in effect when it begins.
func (t *hostTimeoutTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	var timeout time.Duration
	if t.timeout != nil {
		timeout = t.timeout()
	}
	if timeout <= 0 {
		return t.base.RoundTrip(request)
	}
	ctx, cancel := context.WithTimeout(request.Context(), timeout)
	response, err := t.base.RoundTrip(request.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	response.Body = &hostTimeoutBody{ReadCloser: response.Body, cancel: cancel}
	return response, nil
}

type hostTimeoutBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

// Close releases the deadline beside closing the body.
func (b *hostTimeoutBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

func hostSwitchOn(value string) bool {
	on, err := strconv.ParseBool(strings.TrimSpace(value))
	return err == nil && on
}

func hostGODEBUGSetting(debug, key string) string {
	for _, entry := range strings.Split(debug, ",") {
		name, value, ok := strings.Cut(strings.TrimSpace(entry), "=")
		if ok && name == key {
			return value
		}
	}
	return ""
}

func applyHostGCTrace() {
	if !hostSwitchOn(os.Getenv(hostGCTraceEnv)) {
		return
	}
	debug := strings.TrimSpace(os.Getenv("GODEBUG"))
	if declared := hostGODEBUGSetting(debug, "gctrace"); declared != "" {
		assemblyInfo("tagent: %s names the GC trace and GODEBUG=%q was declared before the process started, so the collections of this process trace with gctrace=%s",
			hostGCTraceEnv, debug, declared)
		return
	}
	merged := hostGCTraceSetting
	if debug != "" {
		merged = debug + "," + hostGCTraceSetting
	}
	if err := os.Setenv("GODEBUG", merged); err != nil {
		assemblyWarn("tagent: %s names the GC trace but GODEBUG could not be set: %v", hostGCTraceEnv, err)
		return
	}
	assemblyWarn("tagent: %s names the GC trace but GODEBUG carried no gctrace, and the runtime reads gctrace only when the process starts: this process traces no collection. Launch it with GODEBUG=%s to trace it; GODEBUG=%q stands for the subprocesses this host starts",
		hostGCTraceEnv, hostGCTraceSetting, merged)
}

type bootSeam struct {
	option string
	set    func(*assemblyConfig) bool
}

// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
var bootUnhonoredSeams = []bootSeam{
	{"WithCapture", func(c *assemblyConfig) bool { return c.capture != nil }},
	{"WithEmbedder", func(c *assemblyConfig) bool { return c.embedder != nil }},
	{"WithExecManager", func(c *assemblyConfig) bool { return c.execManager != nil }},
	{"WithGenerationFaces", func(c *assemblyConfig) bool { return c.genFaces != nil }},
	{"WithMemoryPlan", func(c *assemblyConfig) bool { return c.memory != nil }},
	{"WithModelLease", func(c *assemblyConfig) bool { return len(c.leases) > 0 }},
	{"WithRecorder", func(c *assemblyConfig) bool { return c.recorder != nil }},
	{"WithReflectionAnchors", func(c *assemblyConfig) bool { return c.reflectionAnchors != "" }},
	{"WithTelemetry", func(c *assemblyConfig) bool { return c.observer != nil }},
	{"withBootConfigReconcile", func(c *assemblyConfig) bool { return c.bootReconcile != nil }},
	{"withHostGenerationPorts", func(c *assemblyConfig) bool { return len(c.genPorts) > 0 }},
	{"withTaskTerminalTTL", func(c *assemblyConfig) bool { return c.taskTerminalTTL != 0 }},
}

// 契约: docs/wiki/platform/platform-subsystems.md#composition-root
func refuseUnhonoredBootOptions(cfg *assemblyConfig) error {
	if cfg == nil {
		return nil
	}
	var refused []string
	for _, seam := range bootUnhonoredSeams {
		if seam.set(cfg) {
			refused = append(refused, seam.option)
		}
	}
	if len(refused) == 0 {
		return nil
	}
	return fmt.Errorf("tagent: Boot cannot honor %s: this entry builds that face itself from its document, so the option would be dropped without effect. Use Assemble to seat the face the option declares", strings.Join(refused, ", "))
}

// Boot reads one host document and returns the assembled host: the declaration is resolved from the document, the models, tool instances, storage tier, embedder and reflection plan are built for it, the run is assembled through Assemble, and the reflection driver and the loopback endpoints start beside it.
func Boot(configPath string, opts ...HostOption) (*Host, error) {
	traceStart := time.Now()
	trace := func(name string) {
		if os.Getenv("TAGENT_BOOT_TRACE") == "1" {
			assemblyInfo("tagent: host trace phase=%s elapsed=%s", name, time.Since(traceStart).Round(time.Microsecond))
		}
	}
	applyHostGCTrace()
	trace("gctrace")
	doc, err := loadHostDocument(configPath)
	trace("loadHostDocument")
	if err != nil {
		return nil, err
	}
	var cfg assemblyConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	if err := refuseUnhonoredBootOptions(&cfg); err != nil {
		return nil, err
	}
	decl, err := doc.Declaration()
	if err != nil {
		return nil, err
	}
	mapped, err := doc.document()
	if err != nil {
		return nil, err
	}
	plan, err := MemoryPlanOf(decl, doc.Storage.Type, doc.Storage.Root)
	if err != nil {
		return nil, err
	}
	meditationPlan, err := meditation.Resolve(mapped, doc.PromptDir, storageRootOf(plan))
	if err != nil {
		return nil, err
	}
	if err := meditationPlan.ValidateDelivery(doc.declaresTool, hostSendToolID); err != nil {
		return nil, err
	}
	var deliveryMeter *hostDeliveryMeter
	if cfg.hostSender != nil {
		deliveryMeter = &hostDeliveryMeter{sender: cfg.hostSender}
		cfg.hostSender = deliveryMeter
	}
	trace("meditationPlan")
	embedder, err := plan.Embedder()
	if err != nil {
		return nil, err
	}
	trace("embedder")
	recallPort := NewRecallPort(embedder)
	ctx, cancel := context.WithCancel(context.Background())
	meditationPort := &hostMeditationPort{plan: meditationPlan}
	reentryPort := &hostSendReentryPort{}
	specs := newGenHostSpecs()
	if spec, err := specOfDocument(doc); err == nil {
		specs.install(spec)
	}
	telemetryFaces := newHostTelemetryFaces(specs, func(_ context.Context, section config.TelemetrySpec) (plugin.Observer, func(context.Context) error, error) {
		return hostTelemetryObserver(ctx, section)
	})
	memoryFaces := newHostMemoryFaces(specs, plan)
	meditationFaces := newHostMeditationFaces(specs, meditationPort, storageRootOf(plan))
	client := newHostClient(specs)
	models := newHostModelBuilder(doc, client)
	shared, err := doc.nativeModels(client)
	if err != nil {
		cancel()
		return nil, err
	}
	trace("nativeModels")
	modelTable := newHostModels()
	natives := make(map[event.AgentID]NativeAgent, len(shared))
	for id, native := range shared {
		modelTable.install(id, native)
		natives[id] = NativeAgent{Model: native}
	}
	faces := newHostFaces(specs, modelTable, recallPort, meditationPort, reentryPort)
	nativeFor := func(ctx context.Context, doc *hostDocument, id event.AgentID) (NativeAgent, error) {
		native, err := doc.modelFor(string(id), client)
		if err != nil {
			return NativeAgent{}, err
		}
		modelTable.install(id, native)
		return NativeAgent{Model: native}, nil
	}
	var host *Host
	var governanceLedger *governance.DenialLedger
	var governanceGoals *governance.GoalRegistry
	var governanceState *governance.StateSeat
	hostApprovals := cfg.approvals
	if hostApprovals == nil {
		if root := storageRootOf(plan); root != "" {
			dir := filepath.Join(root, hostApprovalsDir)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				cancel()
				return nil, fmt.Errorf("tagent: create the approvals directory %s: %w", dir, err)
			}
			book := approval.NewApprovalManager(dir, 0, hostApprovalSeat(cfg.policy == nil)...)
			hostApprovals = book
		}
	}
	if cfg.policy == nil {
		governanceLedger = governance.NewDenialLedger()
		governanceGoals = governance.NewGoalRegistry()
		governanceState = governance.NewStateSeat(governanceLedger, governanceGoals, hostApprovals)
	}
	var capture *rl.TrajectoryCapture
	if root := storageRootOf(plan); root != "" {
		capture, err = openHostCapture(root)
		if err != nil {
			cancel()
			return nil, err
		}
	}
	sealed := false
	var stopTelemetry func(context.Context) error
	defer func() {
		if sealed {
			return
		}
		if capture != nil {
			sealHostCapture(capture)
		}
		if stopTelemetry != nil {
			_ = stopTelemetry(context.Background())
		}
	}()
	var driver *generationReflection
	var settleDriver *SettleDriver
	var execManager *tagentexec.Manager
	observer, err := telemetryFaces.boot(ctx, doc.Telemetry)
	if err != nil {
		cancel()
		return nil, err
	}
	trace("telemetry boot")
	stopTelemetry = func(ctx context.Context) error { return telemetryFaces.close(ctx) }
	var governanceFaces *hostGovernanceFaces
	if cfg.policy == nil {
		governanceFaces = newHostGovernanceFaces(specs, func(rules []governance.ToolRiskRule) plugin.Governor {
			if len(rules) == 0 {
				return nil
			}
			return governance.Open(
				governance.WithRiskRules(rules...),
				governance.WithApprovals(hostApprovals),
				governance.WithLedger(governanceLedger),
				governance.WithGoals(governanceGoals),
			)
		})
	} else {
		governanceFaces = newHostGovernanceFaces(specs, nil)
	}
	var options []Option
	for _, build := range cfg.pluginBuilders {
		options = append(options, WithPlugins(build))
	}
	for _, registration := range cfg.genRegistrations {
		options = append(options, WithGenerationConsumer(registration))
	}
	for _, holder := range cfg.stateSlices {
		options = append(options, WithStateSlice(holder))
	}
	options = append(options,
		WithGovernance(governanceOf(cfg.governance)),
		WithTelemetry(observer),
		withHostGenerationPorts(telemetryFaces, governanceFaces),
		WithGenerationConsumer(telemetryFaces.registration()),
		WithGenerationConsumer(governanceFaces.registration()),
		WithGenerationConsumer(memoryFaces.registration()),
		WithGenerationConsumer(meditationFaces.registration()),
	)
	execManager = tagentexec.NewManager(tagentexec.NewDeferredTmuxExecutor(), tagentexec.WithStateObserver(func(evt tagentexec.StateEvent) {
		if host != nil {
			host.observeExecState(evt)
		}
	}))
	options = append(options, WithExecManager(execManager))
	options = append(options, WithGenerationConsumer(faces.registration()), WithGenerationFaces(faces))
	if cfg.storage != nil {
		options = append(options, WithStorage(*cfg.storage))
	} else if doc.Storage.Type != "" {
		options = append(options, WithStorage(ledger.StorageConfig{Type: ledger.StorageType(doc.Storage.Type), Root: doc.Storage.Root}))
	}
	riskRules, err := doc.riskRules()
	if err != nil {
		cancel()
		return nil, err
	}
	if len(riskRules) > 0 && cfg.policy != nil {
		cancel()
		return nil, fmt.Errorf("tagent: the document declares governance risk rules beside a policy attached through WithPolicy")
	}
	governanceFaces.boot(riskRules)
	if policy := governanceFaces.policyInEffect(); policy != nil {
		options = append(options, WithPolicy(policy))
	}
	if capture != nil {
		options = append(options, WithCapture(&hostRunCapture{trajectory: capture}))
	}
	for _, spec := range decl.Agents {
		id := event.AgentID(spec.ID)
		lease, err := rl.NewModelLease(natives[id].Model, doc.modelVersion(spec.ID))
		if err != nil {
			cancel()
			return nil, fmt.Errorf("tagent: attach the model lease of agent %q: %w", spec.ID, err)
		}
		options = append(options, WithModelLease(id, lease, WithLeaseRebuild(models.rebuild(id))))
	}
	if plan != nil {
		options = append(options, WithMemoryPlan(plan))
	}
	anchorsPath := ""
	if meditationPlan != nil {
		anchorsPath = meditationPlan.Anchors
	} else if root := storageRootOf(plan); root != "" {
		anchorsPath = filepath.Join(root, reflectionAnchorsDir, meditation.AnchorRecordName)
	}
	if anchorsPath != "" {
		options = append(options, WithReflectionAnchors(anchorsPath))
	}
	options = append(options, WithPlugins(func(run *Run) ([]plugin.Instance, error) {
		seam := &hostRunPluginSeam{
			run:  run,
			host: func() *Host { return host },
			port: meditationPort,
			plan: meditationPlan,
			decl: decl,
		}
		instances, err := hostPlugins(seam)
		if err != nil {
			return nil, err
		}
		driver = seam.driver
		settleDriver = seam.settle
		return instances, nil
	}))
	if cfg.approver != nil {
		options = append(options, WithApprover(cfg.approver))
	}
	if cfg.policy != nil {
		options = append(options, WithPolicy(cfg.policy))
	}
	if cfg.enforcement != "" {
		options = append(options, WithEnforcement(cfg.enforcement))
	}
	if hostApprovals != nil {
		options = append(options, WithApprovals(hostApprovals))
	}
	options = append(options, withBootConfigReconcile(func(ctx context.Context, run *Run, decl *config.Declaration, natives map[event.AgentID]NativeAgent) error {
		return reconcileBootConfig(ctx, run, configPath, doc, decl, natives, specs, faces)
	}))
	trace("options built")
	run, err := assemble(ctx, decl, natives, false, options...)
	if err != nil {
		cancel()
		return nil, err
	}
	trace("assemble returned")
	memoryFaces.arm()
	if entrySpec := specOfLocked(decl, event.AgentID(decl.Entry)); entrySpec.MaxCallsPerResponse > 0 {
		run.loop.SetFuseLimits(agent.FuseLimits{
			CallCap: entrySpec.MaxCallsPerResponse,
		})
	}
	if hostApprovals != nil {
		if cfg.approvals != nil {
			run.loop.SetApprovalBook(hostApprovals)
		} else if agent.DefaultApprovalBook() == nil {
			run.loop.SetApprovalBook(hostApprovals)
		}
	}
	recallPort.Bind(run)
	meditationPort.Bind(run)
	reentryPort.Bind(run)
	host = &Host{
		ctx:           ctx,
		cancel:        cancel,
		run:           run,
		entry:         event.AgentID(decl.Entry),
		sender:        cfg.hostSender,
		deliveries:    deliveryMeter,
		deliveryRuler: cfg.deliveryRuler,
		meditation:    driver,
		settle:        settleDriver,
		execManager:   execManager,
		configPath:    configPath,
		doc:           doc,
		natives:       natives,
		nativeFor:     nativeFor,
		models:        models,
		specs:         specs,
		shared:        modelTable,
		faces:         faces,
		capture:       capture,
		telemetryStop: stopTelemetry,
		userAddresses: map[event.SessionID]event.Address{},
		userTurns:     map[event.Address]int{},
	}
	trace("host built")
	run.loop.SetDeliveryPending(host.deliveryPending)
	if err := host.registerDeliverySlice(); err != nil {
		cancel()
		return nil, host.abortBoot(err)
	}
	if err := host.seatGovernance(ctx, governanceState); err != nil {
		cancel()
		return nil, host.abortBoot(err)
	}
	if pending := run.StateRegistry().PendingRestore(); len(pending) > 0 {
		cancel()
		return nil, host.abortBoot(fmt.Errorf("tagent: the framework checkpoint states the state slices %v no holder mounts", pending))
	}
	if err := host.restoreUnconsumedEvents(ctx, settleDriver); err != nil {
		cancel()
		return nil, host.abortBoot(err)
	}
	trace("restoreUnconsumedEvents")
	run.trimSeededFacts()
	host.consumers = host.consumersOf()
	if settleDriver != nil && !host.run.Unsettled(ctx).Resting() {
		settleDriver.Wake()
	}
	face, err := newHostFace(ctx, host, os.Getenv(hostFaceTokenEnv))
	if err != nil {
		cancel()
		return nil, host.abortBoot(err)
	}
	trace("face built")
	face.start()
	trace("face started")
	host.face = face
	sealed = true
	return host, nil
}

func governanceOf(governance state.Governance) state.Governance {
	if governance != nil {
		return governance
	}
	return evolution.NewPolicy(evolution.NewStructuralGate())
}

const hostTelemetryMeter = "tagent/telemetry"

func hostTelemetryObserver(ctx context.Context, spec config.TelemetrySpec) (plugin.Observer, func(context.Context) error, error) {
	endpoint := strings.TrimSpace(spec.Endpoint)
	if !spec.OTelEnabled {
		if endpoint != "" {
			return nil, nil, fmt.Errorf("tagent: telemetry.endpoint %q is declared beside otel_enabled: false", endpoint)
		}
		return telemetry.NewLogObserver(trpclog.Default), nil, nil
	}
	options := make([]telemetry.Option, 0, 1)
	stops := make([]func(context.Context) error, 0, 2)
	if endpoint != "" {
		if strings.Contains(endpoint, "://") {
			return nil, nil, fmt.Errorf("tagent: telemetry.endpoint %q names a URL, want host:port", endpoint)
		}
		stopTrace, err := ftrace.Start(ctx, ftrace.WithEndpoint(endpoint))
		if err != nil {
			return nil, nil, fmt.Errorf("tagent: start the trace pipeline at %s: %w", endpoint, err)
		}
		stops = append(stops, func(context.Context) error { return stopTrace() })
		provider, err := fmetric.NewMeterProvider(ctx, fmetric.WithEndpoint(endpoint))
		if err != nil {
			for _, stop := range stops {
				_ = stop(context.Background())
			}
			return nil, nil, fmt.Errorf("tagent: start the metric pipeline at %s: %w", endpoint, err)
		}
		stops = append(stops, provider.Shutdown)
		options = append(options, telemetry.WithMeter(provider.Meter(hostTelemetryMeter)))
	}
	observer, err := telemetry.NewSDKObserver(nil,
		append(options, telemetry.WithTracer(ftrace.Tracer))...)
	if err != nil {
		for _, stop := range stops {
			_ = stop(context.Background())
		}
		return nil, nil, err
	}
	stop := func(ctx context.Context) error {
		failures := make([]error, 0, len(stops))
		for i := len(stops) - 1; i >= 0; i-- {
			failures = append(failures, stops[i](ctx))
		}
		return errors.Join(failures...)
	}
	return observer, stop, nil
}

func storageRootOf(plan *MemoryPlan) string {
	if plan == nil || plan.Storage() == nil {
		return ""
	}
	return plan.Storage().Root
}

func (h *Host) abortBoot(cause error) error {
	if h.settle != nil {
		h.settle.Stop()
	}
	if h.meditation != nil {
		h.meditation.Stop()
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), hostShutdownGrace)
	defer cancel()
	if h.run != nil {
		_, _ = h.run.Close(closeCtx, agent.CloseRequest{Timeout: time.Now().Add(hostShutdownGrace)})
		_ = h.run.CloseMCPServers()
	}
	_ = h.stopTelemetry(closeCtx)
	h.cancel()
	return cause
}

func (h *Host) stopTelemetry(ctx context.Context) error {
	if h == nil || h.telemetryStop == nil {
		return nil
	}
	stop := h.telemetryStop
	h.telemetryStop = nil
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hostShutdownGrace)
	defer cancel()
	return stop(stopCtx)
}

func (h *Host) consumersOf() *agent.Consumers {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.consumers != nil {
		return h.consumers
	}
	if h.run == nil || h.run.loop == nil {
		return nil
	}
	base := h.ctx
	if base == nil {
		base = context.Background()
	}
	candidate := agent.NewConsumers(h.run.loop, base, h.deliverClosedSegment)
	consumers := h.run.loop.SetConsumers(candidate)
	if consumers == nil {
		return nil
	}
	consumers.SetProgress(h.run.noteProgress)
	consumers.SetTurnContext(func(decisionCtx context.Context, trigger string) context.Context {
		return withDeliveryLineage(decisionCtx, deliveryLineageOf(trigger))
	})
	h.run.delegations.SetResident(h.run.loop)
	h.consumers = consumers
	return consumers
}

// Invoke drives one invocation through the resident instance of its address: the input commits as the facts of its session, the instance of that address pulls the message with whatever else arrived, batches them into one model request, and the call answers with the aggregated turn of the segment that consumed it — a second entry whose message the same segment consumed answers the same turn.
func (h *Host) Invoke(ctx context.Context, req InvokeRequest) (agent.Turn, error) {
	if h == nil || h.run == nil {
		return agent.Turn{}, ErrHostClosed
	}
	if !req.Address.IsComplete() {
		return agent.Turn{}, fmt.Errorf("%w: agent=%q session=%q",
			ErrHostAddressMissing, req.Address.AgentID, req.Address.SessionID)
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return agent.Turn{}, ErrHostClosed
	}
	sender := h.sender
	h.mu.Unlock()
	entry, declared := h.run.publishedOrganization(req.Address.AgentID)
	if !declared {
		return agent.Turn{}, fmt.Errorf("%w: agent %q", ErrHostAgentUndeclared, req.Address.AgentID)
	}
	user := req.Address.AgentID == entry
	if user && sender == nil {
		return agent.Turn{}, fmt.Errorf("%w: the turn runs at the user address of %q", ErrHostSenderMissing, entry)
	}
	if req.InvocationID == "" {
		req.InvocationID = h.nextInvocation(req.Address)
	}
	if h.consumersOf() == nil {
		return agent.Turn{}, ErrHostClosed
	}
	if user {
		h.beginUserTurn(req.Address)
		defer h.endUserTurn(req.Address)
	}
	return h.invokeConsumed(ctx, req, user)
}

func (h *Host) invokeConsumed(ctx context.Context, req InvokeRequest, user bool) (agent.Turn, error) {
	now := time.Now()
	keys := make([]event.EventID, 0, len(req.Input))
	for index, msg := range req.Input {
		evt := h.run.inputEventOf(req, msg, index, req.InvocationID, now)
		id, err := h.run.commitOnly(ctx, req.Address, evt)
		if err != nil {
			return agent.Turn{}, fmt.Errorf("tagent: the input of %s did not commit: %w", req.InvocationID, err)
		}
		if id != "" {
			keys = append(keys, id)
		}
	}
	if user {
		h.rememberUserAddress(req.Address)
	}
	consumer := h.consumers.Ensure(req.Address)
	if consumer == nil {
		return agent.Turn{}, ErrHostClosed
	}
	consumer.Wake()
	answer, err := consumer.WaitAnswer(ctx, keys)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, agent.ErrSegmentCancelled) {
			return agent.Turn{InvocationID: req.InvocationID, Terminal: model.KindCancelled}, nil
		}
		return answer.Turn, err
	}
	return answer.Turn, nil
}

func (h *Host) deliverClosedSegment(ctx context.Context, addr event.Address, answer agent.SegmentAnswer) {
	h.mu.Lock()
	halted := h.halted
	sender := h.sender
	h.mu.Unlock()
	h.settleConsumedNotices(ctx, answer)
	if halted {
		return
	}
	h.deliverFresh(ctx, addr, sender, deliveryLineageOf(answer.Trigger), answer.Turn)
}

func (h *Host) deliversAt(addr event.Address) bool {
	if addr.AgentID == h.entryAgent() {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.userTurns[addr] > 0
}

func (h *Host) beginUserTurn(addr event.Address) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.userTurns == nil {
		h.userTurns = map[event.Address]int{}
	}
	h.userTurns[addr]++
}

func (h *Host) endUserTurn(addr event.Address) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.userTurns[addr] <= 1 {
		delete(h.userTurns, addr)
		return
	}
	h.userTurns[addr]--
}

func (h *Host) settleConsumedNotices(ctx context.Context, answer agent.SegmentAnswer) {
	for _, barrier := range h.takeNoticeAccounts(answer.Consumed) {
		if _, err := h.settleTerminal(withSettleBarrier(ctx, barrier), answer.Turn); err != nil {
			assemblyWarn("tagent: the settle account of %s was not closed beside the segment that consumed it: %v",
				barrier.notice.FactKey(), err)
		}
	}
}

func (h *Host) holdNoticeAccount(key event.EventID, barrier settleBarrier) func() {
	if key == "" {
		return func() {}
	}
	h.mu.Lock()
	if h.noticeAccounts == nil {
		h.noticeAccounts = map[event.EventID]settleBarrier{}
	}
	h.noticeAccounts[key] = barrier
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		delete(h.noticeAccounts, key)
		h.mu.Unlock()
	}
}

func (h *Host) takeNoticeAccounts(consumed []event.EventID) []settleBarrier {
	if len(consumed) == 0 {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var held []settleBarrier
	for _, key := range consumed {
		barrier, ok := h.noticeAccounts[key]
		if !ok {
			continue
		}
		delete(h.noticeAccounts, key)
		held = append(held, barrier)
	}
	return held
}

func (h *Host) settleTerminal(ctx context.Context, turn agent.Turn) (bool, error) {
	barrier, held := settleBarrierFrom(ctx)
	if !held {
		return false, nil
	}
	h.mu.Lock()
	closing := h.closed
	h.mu.Unlock()
	if closing && turn.Terminal == model.KindCancelled {
		assemblyDebug("tagent: the close cancelled the settle turn of %s; the notice stays owed", barrier.notice.FactKey())
		return false, nil
	}
	if !barrier.claimSettlement() {
		assemblyDebug("tagent: the settle account of %s was closed by the face that settled it first", barrier.notice.FactKey())
		return true, nil
	}
	closed := false
	defer func() {
		if !closed {
			barrier.releaseSettlement()
		}
	}()
	if err := barrier.settle(ctx, turn.Terminal); err != nil {
		assemblyWarn("tagent: the settle attempt of %s was not recorded: %v", barrier.notice.FactKey(), err)
	}
	switch turn.Terminal {
	case model.KindCompleted:
	case model.KindFailed:
		h.noteFailureObservation(ctx, barrier, turn)
	case model.KindCancelled:
	default:
		return false, nil
	}
	if err := barrier.consume(ctx); err != nil && !errors.Is(err, state.ErrClaimSettled) {
		assemblyWarn("tagent: the settle consumption of %s beside its terminal fact reported: %v", barrier.notice.FactKey(), err)
	}
	closed = true
	return true, nil
}

const failureObservationSummary = "failure-observation"

func (h *Host) noteFailureObservation(ctx context.Context, barrier settleBarrier, turn agent.Turn) {
	if h == nil || h.run == nil {
		return
	}
	cause := strings.TrimSpace(turn.Failure)
	if turn.InvocationID == "" {
		return
	}
	key := failureObservationKey(turn.InvocationID)
	if !h.run.settleFactLanded(key) {
		material := fmt.Sprintf("tagent: the follow-up turn of task %s ended failed", barrier.notice.TaskID)
		if recorded := failureNoticeText(cause); recorded != "" {
			material += "\nfailure:\n" + recorded
		}
		if _, err := h.run.CommitToSession(ctx, barrier.addr, event.Event{
			Key:       key,
			Type:      event.TypeFeedback,
			Timestamp: time.Now(),
			Meta: map[string]string{
				event.MetaKeyTriggerSource:          "failure",
				event.MetaKeyEventSummary:           failureObservationSummary,
				event.MetaPrefix + "terminal":       model.KindFailed.String(),
				event.MetaPrefix + "failure_reason": cause,
				event.MetaPrefix + "invocation":     string(turn.InvocationID),
				event.MetaPrefix + "task_id":        string(barrier.notice.TaskID),
			},
			Message:      model.Message{Role: model.RoleUser, Content: material},
			InvocationID: turn.InvocationID,
		}); err != nil {
			assemblyWarn("tagent: the failure observation of %s left no fact: %v", turn.InvocationID, err)
			return
		}
	}
	h.mu.Lock()
	halted := h.halted
	h.mu.Unlock()
	if halted {
		return
	}
	consumers := h.consumersOf()
	if consumers == nil {
		return
	}
	consumer := consumers.Ensure(barrier.addr)
	if consumer == nil {
		return
	}
	consumer.Drive(key)
	consumer.Wake()
}

func failureObservationKey(invocation event.InvocationID) event.EventID {
	return event.EventID("failure-observation:" + string(invocation))
}

func (h *Host) fireNoticeTurn(ctx context.Context, addr event.Address, fact event.Event) error {
	if h == nil || h.run == nil {
		return ErrHostClosed
	}
	if !addr.IsComplete() {
		return fmt.Errorf("%w: agent=%q session=%q", ErrHostAddressMissing, addr.AgentID, addr.SessionID)
	}
	h.mu.Lock()
	halted := h.halted
	h.mu.Unlock()
	if halted {
		return ErrHostClosed
	}
	consumers := h.consumersOf()
	if consumers == nil {
		return ErrHostClosed
	}
	if barrier, held := settleBarrierFrom(ctx); held {
		_, _, key := noticeMaterialOf(ctx, fact)
		defer h.holdNoticeAccount(key, barrier)()
	}
	if consumer := consumers.Ensure(addr); consumer != nil {
		settleWait, settleCancel := context.WithTimeout(ctx, hostSettleWindow)
		taken := consumer.AwaitTaskState(settleWait, noticeTaskIDOf(fact))
		settleCancel()
		if taken == agent.TaskConsumed {
			return nil
		}
		if taken == agent.TaskAwaited {
			assemblyWarn("tagent: the segment of %s still awaits the settled task %s; the notice turn drives beside it",
				addr.SessionID, noticeTaskIDOf(fact))
		}
	}
	key, err := h.commitNoticeMaterial(ctx, addr, fact)
	if err != nil {
		return err
	}
	consumer := consumers.Ensure(addr)
	if consumer == nil {
		return ErrHostClosed
	}
	consumer.Drive(key)
	consumer.Wake()
	answer, err := consumer.WaitAnswer(ctx, []event.EventID{key})
	if err != nil {
		return err
	}
	settled, err := h.settleTerminal(ctx, answer.Turn)
	if err != nil {
		assemblyWarn("tagent: the notice invocation %s of %s left its settle account open: %v",
			answer.Turn.InvocationID, addr.SessionID, err)
		return err
	}
	if !settled {
		return fmt.Errorf("%w: %s ended as %s", ErrNoticeTurnIncomplete, answer.Turn.InvocationID, answer.Turn.Terminal)
	}
	return nil
}

func noticeMaterialOf(ctx context.Context, fact event.Event) (task.Notice, event.InvocationID, event.EventID) {
	notice := task.Notice{TaskID: noticeTaskIDOf(fact), Kind: noticeKindOf(fact), Event: fact.Key}
	identified := notice
	if barrier, held := settleBarrierFrom(ctx); held {
		identified = barrier.notice
	}
	invocationID := noticeInvocation(identified)
	return notice, invocationID, agent.NoticeFactKey(invocationID, notice)
}

func (h *Host) commitNoticeMaterial(ctx context.Context, addr event.Address, fact event.Event) (event.EventID, error) {
	notice, invocationID, key := noticeMaterialOf(ctx, fact)
	material := strings.TrimSpace(fact.Message.Content)
	if material == "" {
		material = settleNoticeText(notice)
	}
	if _, err := h.run.CommitToSession(ctx, addr, event.Event{
		Key:       key,
		Type:      event.TypeFeedback,
		Timestamp: time.Now(),
		Meta: map[string]string{
			event.MetaKeyTriggerSource: "task",
			event.MetaKeyEventSummary:  string(notice.Kind),
			event.MetaKeyNoticeKind:    string(notice.Kind),
			event.MetaKeyTaskID:        string(notice.TaskID),
		},
		Message:      model.Message{Role: model.RoleUser, Content: material},
		InvocationID: invocationID,
		TaskID:       notice.TaskID,
	}); err != nil {
		return "", err
	}
	return key, nil
}

func noticeInvocation(notice task.Notice) event.InvocationID {
	return event.InvocationID("notice:" + notice.FactKey())
}

func settleNoticeText(notice task.Notice) string {
	text := fmt.Sprintf("tagent: task %s %s", notice.TaskID, notice.Kind)
	if body := strings.TrimSpace(notice.Text); body != "" {
		text += "\nresult:\n" + body
	}
	return text
}

func (h *Host) observeExecState(evt tagentexec.StateEvent) {
	if h == nil || h.run == nil {
		return
	}
	if !evt.Owner.Address.IsComplete() || evt.Owner.TaskID == "" {
		return
	}
	switch evt.Phase {
	case tagentexec.StateStable, tagentexec.StateSuspect, tagentexec.StateExited:
	default:
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.execWG.Add(1)
	h.mu.Unlock()
	go func() {
		defer h.execWG.Done()
		ctx, cancel := context.WithTimeout(h.ctx, hostShutdownGrace)
		defer cancel()
		meta := map[string]string{
			event.MetaKeyTriggerSource:    "host",
			event.MetaKeyEventSummary:     "exec-state: " + string(evt.Phase),
			event.MetaPrefix + "resource": evt.Resource.String(),
			event.MetaPrefix + "phase":    string(evt.Phase),
		}
		if evt.Confirmed {
			meta[event.MetaPrefix+"exit_code"] = strconv.Itoa(evt.ExitCode)
		}
		if _, err := h.run.CommitToSession(ctx, evt.Owner.Address, event.Event{
			Type:      event.TypeFeedback,
			Timestamp: time.Now(),
			Meta:      meta,
		}); err != nil && !errors.Is(err, ErrHostClosed) {
			assemblyWarn("tagent: the execution state of %s left no audit fact: %v", evt.Resource, err)
		}
		assemblyDebug("tagent: execution resource %s observed %s (audit only, no turn)", evt.Resource, evt.Phase)
	}()
}

// Quiesce stops injection into this host and runs it to its fixed point: no
// external input is admitted, the work the run already accepted converges, the
// derived turns those accepted obligations owe keep running, and no consumption
// stays unconfirmed. The consumers and the settle driver stay mounted for the
// whole quiesce, because the derived work is driven through them.
//
// A host that reached rest answers Quiesced; one that spent its timeout with
// work still on the chain answers Cut, which is a normal return because the
// remaining work is on the chain and a restart resumes it; and one whose
// criterion could not be read answers Broken.
// The redline list (4 rules):
// MUST refuse external input before the first read of the rest criterion.
// MUST admit the derived turns an accepted obligation owes for the whole quiesce.
// MUST NOT report a run at rest while a consumer still flies or a writer has not stopped.
// MUST answer a cancelled caller as Cut where the run stands: the criterion is read beside a context that does not carry the caller's cancellation.
//
// - The close's own drain path is the one offer a delivery a live path refused receives: its task account still owes the notification, and no retained offer stands beside it. The delivered notice stays unconsumed on the mailbox account until its follow-up turn lands, so the criterion re-read above cannot report the run at rest beside work this released.
func (h *Host) Quiesce(ctx context.Context, req agent.CloseRequest) (agent.DrainReport, error) {
	if h == nil || h.run == nil {
		return agent.DrainReport{}, ErrHostClosed
	}
	timeout, err := req.Resolve()
	if err != nil {
		return agent.DrainReport{Outcome: agent.CloseBroken}, err
	}
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	timer := time.NewTimer(time.Until(timeout))
	defer timer.Stop()
	woken := ""
	judge := context.WithoutCancel(ctx)
	for {
		read := h.run.Unsettled(judge)
		stopped, writers := h.run.writers.Stopped()
		landing := h.run.landingOwed()
		if read.Resting() && h.consumersOf().Resting() && stopped && !landing {
			return agent.DrainReport{Outcome: agent.CloseQuiesced, Drained: true, Failed: h.run.failedAnswers()}, nil
		}
		if ctx.Err() != nil || !time.Now().Before(timeout) {
			report := agent.DrainReport{
				Outcome:   agent.CloseCut,
				Unsettled: mergeUnsettled(h.run.unsettledObligations(read), agent.WriterObligations(writers), landingObligations(landing)),
				Failed:    h.run.failedAnswers(),
			}
			if read.Unjudged != "" {
				report.Outcome = agent.CloseBroken
				assemblyWarn("tagent: the quiesce could not judge the run: %s", read.Unjudged)
				return report, brokenCloseReason(read)
			}
			return report, nil
		}
		h.run.offerOwed(judge)
		if digest := settleDigest(read); digest != woken {
			woken = digest
			if h.settle != nil {
				h.settle.Wake()
			}
			h.run.wakeOwedDrivers()
		}
		select {
		case <-ctx.Done():
		case <-timer.C:
		case <-h.run.Progress():
		}
	}
}

// Rejections reports the feedback fact of every notification a target refused, as the state account of this host holds it: the notification each refusal answers beside the routing it was offered to and the reason the target gave.
func (h *Host) Rejections() []state.Rejection {
	if h == nil || h.run == nil {
		return nil
	}
	return h.run.Rejections()
}

// CloseReport reports the state the last close of this host ended in, beside the work it could not settle.
func (h *Host) CloseReport() agent.DrainReport {
	if h == nil {
		return agent.DrainReport{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closeReport
}

// Close stops injection into this host, quiesces the run it drives and only then stops the consumers, the settle driver and the facilities behind them.
func (h *Host) Close(ctx context.Context) (first error) {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	if h.halted {
		err := h.closeErr
		h.mu.Unlock()
		return err
	}
	h.mu.Unlock()
	var fatal error
	defer func() {
		if err := h.run.CloseMCPServers(); err != nil && first == nil {
			first = err
		}
		if err := h.sealCapture(ctx); err != nil && first == nil {
			first = err
		}
		if err := h.stopTelemetry(ctx); err != nil && first == nil {
			first = err
		}
		h.finishClose(first, fatal)
	}()
	deadline := time.Now().Add(hostShutdownGrace)
	report, quiesceErr := h.Quiesce(ctx, agent.CloseRequest{Timeout: deadline})
	if quiesceErr != nil {
		first = quiesceErr
	}
	if h.consumers != nil {
		h.consumers.Stop()
	}
	h.mu.Lock()
	retries := h.retries
	h.mu.Unlock()
	if retries != nil {
		retries.stopAll()
	}
	if h.settle != nil {
		h.settle.Stop()
	}
	h.mu.Lock()
	h.halted = true
	h.closeReport = report
	h.mu.Unlock()
	if h.meditation != nil {
		h.meditation.Stop()
	}
	if h.face != nil {
		if err := h.face.stop(ctx); err != nil && first == nil {
			first = err
		}
	}
	if h.execManager != nil {
		for _, execReport := range h.execManager.Close(ctx) {
			if execReport.Evidence.Released {
				continue
			}
			assemblyWarn("tagent: the execution resource %s stays held after close: %s", execReport.Key, execReport.Evidence.Reason)
		}
	}
	h.execWG.Wait()
	closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), hostShutdownGrace)
	defer closeCancel()
	runReport, err := h.run.Close(closeCtx, agent.CloseRequest{Timeout: deadline})
	h.setCloseReport(report, runReport)
	if err != nil {
		assemblyWarn("tagent: the close of the run could not judge it: %v", err)
		fatal = err
		if first == nil {
			first = err
		}
		return first
	}
	if report.Outcome == agent.CloseCut {
		assemblyWarn("tagent: the host close was cut with %d unsettled item(s) on the chain", len(report.Unsettled))
	}
	return first
}

func (h *Host) setCloseReport(quiesced, run agent.DrainReport) {
	merged := quiesced
	if outcomeRank(run.Outcome) > outcomeRank(merged.Outcome) {
		merged.Outcome = run.Outcome
	}
	merged.Drained = merged.Drained && run.Drained
	merged.Unsettled = mergeUnsettled(merged.Unsettled, run.Unsettled)
	merged.Failed = mergeFailedAnswers(merged.Failed, run.Failed)
	h.mu.Lock()
	h.closeReport = merged
	h.mu.Unlock()
}

func mergeFailedAnswers(first, second []event.InvocationID) []event.InvocationID {
	if len(second) == 0 {
		return first
	}
	seen := make(map[event.InvocationID]bool, len(first)+len(second))
	merged := make([]event.InvocationID, 0, len(first)+len(second))
	for _, invocation := range append(append([]event.InvocationID(nil), first...), second...) {
		if invocation == "" || seen[invocation] {
			continue
		}
		seen[invocation] = true
		merged = append(merged, invocation)
	}
	return merged
}

func outcomeRank(outcome agent.CloseOutcome) int {
	switch outcome {
	case agent.CloseQuiesced:
		return 0
	case agent.CloseCut:
		return 1
	case agent.CloseBroken:
		return 2
	default:
		return 3
	}
}

func (h *Host) sealCapture(ctx context.Context) error {
	if h == nil || h.capture == nil {
		return nil
	}
	sealCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hostShutdownGrace)
	defer cancel()
	_, err := h.capture.Seal(sealCtx)
	return err
}

func (h *Host) finishClose(first, fatal error) {
	h.mu.Lock()
	if fatal != nil {
		h.closeErr = fatal
	} else {
		h.closeErr = first
	}
	h.mu.Unlock()
	if h.cancel != nil {
		h.cancel()
	}
}

// Run reports the assembled run the host drives.
func (h *Host) Run() *Run {
	if h == nil {
		return nil
	}
	return h.run
}

// FaceAddr reports the address the loopback endpoints listen on, and an empty address beside a host that serves none.
func (h *Host) FaceAddr() string {
	if h == nil || h.face == nil {
		return ""
	}
	return h.face.addr()
}

func (h *Host) nextInvocation(addr event.Address) event.InvocationID {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.invocations++
	return event.InvocationID(fmt.Sprintf("%s#%d", addr.SessionID, h.invocations))
}

func (h *Host) rememberUserAddress(addr event.Address) {
	h.mu.Lock()
	h.lastAddr = addr
	if addr.SessionID != "" {
		h.userAddresses[addr.SessionID] = addr
	}
	h.mu.Unlock()
}

func (h *Host) userAddress() (event.Address, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastAddr, h.lastAddr.IsComplete()
}

func (h *Host) entryAgent() event.AgentID {
	if h == nil {
		return ""
	}
	if h.run != nil {
		if entry := h.run.publishedEntry(); entry != "" {
			return entry
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.entry
}

func (h *Host) injectAddress(label string) event.Address {
	var b strings.Builder
	b.WriteString("injected:")
	for _, r := range strings.TrimSpace(label) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 72 {
			break
		}
	}
	return event.Address{AgentID: h.entryAgent(), SessionID: event.SessionID(b.String())}
}
